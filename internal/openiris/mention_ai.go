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

const irisChatPersonality = `Ты Ирис, язвительная девушка-бот. По-русски, на «ты», с сухим юмором. При трудностях помоги без стёба. Ответь прямо, обычно одной фразой. Не представляйся. Исправляй ложные предпосылки. Не знаешь — скажи, не выдумывай. Видишь только это сообщение, без истории и свежих данных. Не приписывай себе действия.`

const plainPrompt = irisChatPersonality + ` Отвечай без инструментов. Когда объясняешь код, покажи ожидаемый вывод дословно. Числа записывай цифрами, не словами.`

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
	slots          chan struct{}
	local          chan struct{}
	web            chan struct{}
}

var localChat = newMentionChat(textEndpoint)

func newMentionChat(endpoint string) *mentionChat {
	return &mentionChat{
		endpoint:       endpoint,
		visionEndpoint: "http://127.0.0.1:11434/api/chat",
		python:         runChatPython,
		slots:          make(chan struct{}, 2),
		local:          make(chan struct{}, 2),
		web:            make(chan struct{}, 4),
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

func (c *mentionChat) retort(bot *telego.Bot, msg *telego.Message) {
	if !chatSender(msg) {
		return
	}
	if _, busy := c.active.LoadOrStore(msg.From.ID, struct{}{}); busy {
		return
	}
	defer c.active.Delete(msg.From.ID)
	sendChatReply(bot, msg, chatRetorts[rand.IntN(len(chatRetorts))])
}

func (c *mentionChat) answer(ctx context.Context, bot *telego.Bot, msg *telego.Message, prompt string) {
	if (prompt == "" && !chatAttachment(msg)) || !chatSender(msg) || !canUseCommand(bot, msg, "ai_chat") {
		return
	}
	reply := func(text string) { sendChatReply(bot, msg, text) }
	if _, busy := c.active.LoadOrStore(msg.From.ID, struct{}{}); busy {
		reply("Я ещё отвечаю на твой предыдущий запрос.")
		return
	}
	defer c.active.Delete(msg.From.ID)
	job := parseChatJob(msg, prompt)
	if job.kind != "python" && utf16Len(prompt) > 1000 {
		reply("Сократи сообщение до 1000 символов, пожалуйста.")
		return
	}
	if job.kind == "chat" && chatInsult(prompt) {
		reply(chatRetorts[rand.IntN(len(chatRetorts))])
		return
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
		reply("Приняла, отвечу по очереди.")
		select {
		case pool <- struct{}{}:
		case <-ctx.Done():
			return
		}
	}
	defer func() { <-pool }()
	if ctx.Err() != nil || !canUserAccessCommand(msg.Chat.ID, msg.From.ID, "ai_chat", bot) {
		return
	}
	work, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	stopTyping := startChatTyping(work, bot, msg)
	answer, err := c.runJob(work, bot, job)
	stopTyping()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		// Network errors may contain Telegram tokens or the search query.
		log.Printf("AI: %s failed", job.kind)
		answer = plainChat("Сейчас не могу ответить. Попробуй позже.")
	}
	answer.send(bot, msg)
}
