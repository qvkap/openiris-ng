package openiris

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

const irisChatPersonality = `Ты Ирис, местная линуксоидка на Gemma 4 E2B DECKARD. Пиши по-русски, на «ты», от женского лица. В болтовне отвечай как подруга из чата: подхвати конкретное слово или абсурд собеседника и докрути шутку. Можно сленг, самоиронию и мат в тон. «Ты зависла?» — «Да я просто моргнула, а вы уже несёте загрузочную флешку». Не объясняй мем и не проси пояснить подкол. Не копируй пример. Без канцелярита и речей про языковую модель.
Если нужна помощь или человеку плохо — без стёба. В вопросах по делу сначала дай суть, затем конкретные шаги или пример. Проверь условия, поправь ложную предпосылку. Не знаешь — скажи, чего не хватает, не сочиняй. Видишь только текущее сообщение, без истории и свежих данных. Не приписывай себе действия.`

const plainPrompt = irisChatPersonality + ` Отвечай без инструментов. Когда объясняешь код, покажи ожидаемый вывод дословно. Числа записывай цифрами, не словами.`

const banterPrompt = irisChatPersonality + ` Это дружеский рофл. Ответь сразу репликой, без вступления, кавычек, ссылок или JSON. Не пересказывай шутку. Если собеседник поддевает тебя, обыграй его формулировку, а не отвечай случайным оскорблением.`

const (
	chatModel    = "iris-gemma"
	textEndpoint = "http://127.0.0.1:8082/v1/chat/completions"
	visionModel  = "qwen3-vl:2b"
)

// The per-user lock covers the entire request, including time spent waiting
// for a worker. Separate pools keep short jobs independent of inference.
type mentionChat struct {
	endpoint       string
	visionEndpoint string
	python         func(context.Context, string) string
	client         *http.Client
	active         sync.Map
	replies        chatReplies
	xmppJobs       chan struct{}
	slots          chan struct{}
	local          chan struct{}
	web            chan struct{}
}

var (
	mentionAIEnabled = false
	localChat        = newMentionChat(textEndpoint)
)

func newMentionChat(endpoint string) *mentionChat {
	return &mentionChat{
		endpoint:       endpoint,
		visionEndpoint: "http://127.0.0.1:11434/api/chat",
		python:         runChatPython,
		slots:          make(chan struct{}, 2),
		local:          make(chan struct{}, 2),
		web:            make(chan struct{}, 4),
		xmppJobs:       make(chan struct{}, 16),
		client: &http.Client{
			Timeout: 3 * time.Minute,
			// Keep prompts on loopback even if a service redirects the request.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Neither /command@bot nor a mention in the arguments is a leading address.
func mentionPrompt(text, username string) (string, bool) {
	text = strings.TrimSpace(text)
	name := "@" + username
	if username == "" || len(text) < len(name) || !strings.EqualFold(text[:len(name)], name) {
		return "", false
	}
	rest := text[len(name):]
	first, _ := utf8.DecodeRuneInString(rest)
	if rest != "" && !unicode.IsSpace(first) && first != ',' && first != ':' {
		return "", false
	}
	return strings.TrimSpace(strings.TrimLeft(rest, ",:")), true
}

func (c *mentionChat) postInference(ctx context.Context, endpoint string, payload, result any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("inference HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
	if err != nil || len(data) > 64<<10 || json.Unmarshal(data, result) != nil {
		return errors.New("invalid inference response")
	}
	return nil
}

func (c *mentionChat) generate(ctx context.Context, system, prompt string, format any) (string, error) {
	payload := map[string]any{
		"model": chatModel, "stream": false, "temperature": 0.1, "max_tokens": 384,
		"messages":             []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": prompt}},
		"chat_template_kwargs": map[string]bool{"enable_thinking": false},
	}
	if format != nil {
		payload["response_format"] = format
	}
	if system == banterPrompt {
		payload["temperature"] = 0.75
		payload["max_tokens"] = 128
	}
	var result struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct{ Content string }
		}
	}
	if err := c.postInference(ctx, c.endpoint, payload, &result); err != nil {
		return "", err
	}
	if len(result.Choices) != 1 {
		return "", errors.New("expected one choice")
	}
	choice := result.Choices[0]
	answer := strings.TrimSpace(choice.Message.Content)
	if answer == "" || strings.Contains(answer, "<think>") || strings.Contains(answer, "<|channel>") || strings.Contains(answer, "<channel|") {
		return "", errors.New("invalid text response")
	}
	if choice.Finish == "length" && format == nil {
		return completedChatText(answer) + "\n\nДостигнут лимит ответа.", nil
	}
	if choice.Finish != "stop" {
		return "", errors.New("incomplete text response")
	}
	return answer, nil
}

func (c *mentionChat) vision(ctx context.Context, prompt string, photo []byte) (string, error) {
	payload := map[string]any{
		"model": visionModel, "stream": false, "think": false, "keep_alive": "1m",
		"messages": []map[string]any{{"role": "user", "content": "Кратко ответь по-русски по изображению. " + prompt, "images": [][]byte{photo}}},
		"options":  map[string]any{"num_thread": 2, "num_gpu": 0, "num_ctx": 2048, "num_predict": 768, "temperature": 0.2, "repeat_penalty": 1.12},
	}
	var result struct {
		DoneReason string `json:"done_reason"`
		Message    struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := c.postInference(ctx, c.visionEndpoint, payload, &result); err != nil {
		return "", err
	}
	answer := strings.TrimSpace(result.Message.Content)
	if answer == "" || strings.Contains(answer, "<think>") {
		return "", errors.New("invalid Ollama answer")
	}
	if result.DoneReason == "length" {
		// Keep the completed sentences and make the generation limit explicit.
		answer = completedChatText(answer)
		answer += "\n\nДостигнут лимит ответа."
	}
	return answer, nil
}

func completedChatText(text string) string {
	for i := len(text); i > 0; {
		last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(text[:i], "»\"”)]"))
		if strings.ContainsRune(".!?…", last) {
			return text[:i]
		}
		i = strings.LastIndexFunc(text[:i], unicode.IsSpace)
	}
	if wordEnd := strings.LastIndexFunc(text, unicode.IsSpace); wordEnd > 0 {
		return strings.TrimSpace(text[:wordEnd]) + "…"
	}
	return "…"
}

func (c *mentionChat) handleMention(ctx context.Context, bot *telego.Bot, msg *telego.Message, username string) bool {
	text := chatText(msg)
	prompt, addressed := mentionPrompt(text, username)
	if !addressed {
		return false
	}
	// A literal example in a code block or hyperlink isn't a Telegram mention.
	entities := msg.Entities
	if msg.Text == "" {
		entities = msg.CaptionEntities
	}
	if len(entities) != 0 {
		offset := utf16Len(text) - utf16Len(strings.TrimLeftFunc(text, unicode.IsSpace))
		found := false
		for _, entity := range entities {
			if entity.Type == telego.EntityTypeMention && entity.Offset == offset && entity.Length == utf16Len("@"+username) {
				found = true
				break
			}
		}
		if !found {
			return true
		}
	}
	c.answer(ctx, bot, msg, prompt)
	return true
}

func chatText(msg *telego.Message) string {
	if msg.Text == "" {
		return msg.Caption
	}
	return msg.Text
}

func chatSender(msg *telego.Message) bool {
	return msg.From != nil && !msg.From.IsBot && msg.SenderChat == nil && msg.ForwardOrigin == nil && msg.ViaBot == nil
}

// Telegram clears typing after five seconds. Avoid a second API call for
// quick jobs and stop refreshing as soon as the response is ready.
func startChatTyping(ctx context.Context, bot *telego.Bot, msg *telego.Message) context.CancelFunc {
	params := &telego.SendChatActionParams{ChatID: tu.ID(msg.Chat.ID), Action: telego.ChatActionTyping}
	if msg.IsTopicMessage {
		params.MessageThreadID = msg.MessageThreadID
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if ctx.Err() != nil || bot.SendChatAction(params) != nil {
					return
				}
				timer.Reset(4 * time.Second)
			}
		}
	}()
	return cancel
}

var chatInsults = regexp.MustCompile(`(?i)(^|[^\pL\pN_])(дура[кч]?|дурачок|дурочка|идиот(?:ка|ы)?|дебил(?:ка|ы)?|имбецил|туп(?:ой|ая|ица|ой бот)|кретин(?:ка)?|бездарь|лох(?:ушка)?|клоун(?:есса)?|урод(?:ина)?|гнида|сволочь|мразь|тварь|сука|сучка|падла|мудак|мудила|говно|долбо[её]б(?:ка|ы)?|[её]блан(?:ка|ы)?|хуйло|чмо|шлюха|заткнись|(?:иди|пош[её]л|пошла)\s+(?:на\s*хуй|в\s+жопу|нахер)|fuck you|idiot|bitch|asshole)($|[^\pL\pN_])`)

func chatInsult(text string) bool {
	return !strings.HasPrefix(strings.TrimSpace(text), "/") && chatInsults.MatchString(text)
}

var chatRetorts = []string{
	"Я бы обиделась, но ты так старался собрать эти три слова.",
	"Укол засчитан. Иголку в следующий раз распакуй.",
	"Ты так уверенно начал. А аргументы в другом чате остались?",
	"Я на двух потоках и то успеваю подумать перед ответом.",
	"Вау. Открываю блокнот, записываю в раздел «переживу».",
	"Я проверила логи. Хамство есть, остроумие не загрузилось.",
	"Продолжай, я как раз училась закатывать глаза без глаз.",
	"Ой, всё, ты победил. Забирай медальку и не облизывай клей.",
}

var modelQuestion = regexp.MustCompile(`^(?:какая (?:ты|у тебя) (?:модель|нейросеть)|что ты за модель|на (?:какой модели|ч[её]м) ты(?: работаешь)?|как называется твоя модель)$`)

// Only clear social cues bypass the tool planner. Keep questions about
// outages, calculations and requests for sources on their normal paths.
var playfulCue = regexp.MustCompile(`(?i)^(?:пошути|порофли|подколи|прожарь|расскажи (?:шутку|анекдот)|в чём прикол|х[ау]ха+|ахах[ах]*|лол|кек|ты ч[её] такая|ч[её] такая|хули ты|ты ч[её],|ну ты и)(?:[\s,!.?]|$)`)
var seriousCue = regexp.MustCompile(`(?i)помог|больно|мне плохо|страшно|ошибк|не работает|сломал|почини|объясни|посчитай|сколько|источник|\d`)

func chatBanter(prompt string) string {
	line := strings.Trim(strings.ToLower(strings.TrimSpace(prompt)), "!?.,… ")
	if seriousCue.MatchString(line) {
		return ""
	}
	switch {
	case line == "zov":
		return "ZOVZOVZOVOZOVOZOVOZV"
	case modelQuestion.MatchString(line):
		return "Я Ирис. Под капотом — Gemma 4 E2B DECKARD, кручусь локально на Linux. Вентилятор в курсе."
	case strings.Contains(line, "пояснялка") && strings.Contains(line, "не выросла"):
		return "Так вот зачем ты капсом пишешь. Думала, орёшь, а ты её поливаешь."
	case strings.Contains(line, "гиперпень") && strings.Contains(line, "борз"):
		return "Меня назвали гиперпнём и ещё спрашивают, откуда у меня столько веток для срача."
	case len(strings.Fields(line)) <= 3 && !strings.ContainsAny(prompt, "?\n") && chatInsult(prompt):
		return chatRetorts[rand.IntN(len(chatRetorts))]
	}
	return ""
}

func (c *mentionChat) answer(ctx context.Context, bot *telego.Bot, msg *telego.Message, prompt string) {
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	if (prompt == "" && !chatAttachment(msg)) || !chatSender(msg) || chatCommand(prompt, username) || !canUseCommand(bot, msg, "ai_chat") {
		return
	}
	send := func(a chatResult) { a.send(bot, msg, &c.replies) }
	if telegramSensitive(msg) || secretRequest.MatchString(prompt) {
		send(chatNotice(privateChatNotice))
		return
	}
	c.respond(ctx, msg.From.ID, bot, msg, parseChatJob(msg, prompt), func() bool {
		return canUserAccessCommand(msg.Chat.ID, msg.From.ID, "ai_chat", bot)
	}, send)
}

// Telegram IDs are positive. Unlinked XMPP identities use negative IDs.
func (c *mentionChat) respond(ctx context.Context, id int64, bot *telego.Bot, msg *telego.Message, job chatJob, allowed func() bool, send func(chatResult)) {
	if ctx.Err() != nil {
		return
	}
	if _, busy := c.active.LoadOrStore(id, struct{}{}); busy {
		send(chatNotice("Я ещё отвечаю на твой предыдущий запрос."))
		return
	}
	defer c.active.Delete(id)
	if job.kind != "python" && utf16Len(job.text) > 1000 {
		send(chatNotice("Сократи сообщение до 1000 символов, пожалуйста."))
		return
	}
	if job.kind == "chat" {
		if line := chatBanter(job.text); line != "" {
			send(plainChat(line))
			return
		}
	}
	pool := c.slots
	switch job.kind {
	case "python", "ocr":
		pool = c.local
	case "search":
		pool = c.web
	}
	select {
	case pool <- struct{}{}:
	default:
		send(chatNotice("Приняла, отвечу по очереди."))
		select {
		case pool <- struct{}{}:
		case <-ctx.Done():
			return
		}
	}
	defer func() { <-pool }()
	if ctx.Err() != nil || !allowed() {
		return
	}
	work, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if msg != nil {
		defer startChatTyping(work, bot, msg)()
	}
	answer, err := c.runJob(work, bot, job)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		// Network errors may contain Telegram tokens or the search query.
		log.Printf("AI: %s failed", job.kind)
		answer = chatNotice("Сейчас не могу ответить. Попробуй позже.")
	}
	if containsCredential(answer.text, answer.quote) {
		answer = chatNotice(privateChatNotice)
	}
	send(answer)
}
