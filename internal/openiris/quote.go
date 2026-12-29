package openiris

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

const quoteHelp = `💬 Цитаты OpenIris

/q — ответом на сообщение: WebP-стикер
/q 3 — до 10 сообщений, начиная с ответа
/q p — PNG-картинка
/q i — PNG-файл без сжатия Telegram
/q r — включить доступный контекст ответа
/q #263238 — цвет фона; также black, white, blue, red, green, purple
Можно сочетать: /q 3 p r blue
/qcolor {цвет|reset} — свой цвет по умолчанию
/privacy on; /privacy off — скрывать/показывать своё имя в новых цитатах этого чата; /hidden — переключить

Несколько сообщений: только известные боту сообщения этой темы за последние 15 минут (до 256 на чат), без команд. Историю Telegram бот не скачивает; удаление вне бота ему неизвестно. Тексты кэша только в памяти.
Рендеринг локальный, без quote-api: компактный пузырь по размеру текста, Noto Sans, фото профиля через Telegram (если недоступно — инициалы). При /privacy on и для скрытого автора фото не загружается. Медиа пока обозначаются текстом; цветные/премиум-эмодзи и полное оформление 1:1 с QuotLy не поддержаны. Защита исходного сообщения/чата не блокирует цитату: результат отправляется с запретом пересылки и сохранения. Анонимизация не скрывает имя внутри самого текста и не удаляет уже отправленные стикеры.
Рейтинги, архив/поиск, inline, Mini App и платежи QuotLy не перенесены.`

var quoteSchema = []string{
	`CREATE TABLE IF NOT EXISTS quote_preferences (chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, color TEXT NOT NULL DEFAULT '#202c33', hidden INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(chat_id,user_id))`,
}

type quoteOptions struct {
	Count   int
	Format  string
	Color   string
	Context bool
}

func parseQuoteOptions(text string) (quoteOptions, error) {
	options := quoteOptions{Count: 1, Format: "webp"}
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) == 0 {
		return options, errors.New("/q help — справка")
	}
	if len(fields) > 8 {
		return options, errors.New("слишком много параметров; /q help — справка")
	}
	countSet, colorSet, formatSet := false, false, false
	for _, arg := range fields[1:] {
		switch arg {
		case "p", "i":
			if formatSet {
				return options, errors.New("выберите один формат: p или i")
			}
			formatSet = true
			options.Format = arg
		case "r":
			options.Context = true
		default:
			if count, err := strconv.Atoi(arg); err == nil {
				if countSet || count < 1 || count > 10 {
					return options, errors.New("число сообщений: 1…10, указывается один раз")
				}
				countSet, options.Count = true, count
			} else if color, ok := parseQuoteColor(arg); ok {
				if colorSet {
					return options, errors.New("цвет указывается один раз")
				}
				colorSet, options.Color = true, color
			} else {
				return options, fmt.Errorf("неизвестный параметр %q; /q help — поддерживаемый синтаксис", arg)
			}
		}
	}
	return options, nil
}

func parseQuoteColor(value string) (string, bool) {
	value = strings.ToLower(value)
	colors := map[string]string{"black": "#161b22", "white": "#f5f5f5", "blue": "#17365d", "red": "#612b35", "green": "#234b3c", "purple": "#44305e"}
	if color, ok := colors[value]; ok {
		return color, true
	}
	if len(value) != 7 || value[0] != '#' {
		return "", false
	}
	if _, err := strconv.ParseUint(value[1:], 16, 24); err != nil {
		return "", false
	}
	return value, true
}

type quoteAuthor struct {
	UserID   int64
	Name     string
	ChatID   int64
	Username string
}

type quoteContext struct {
	ID        int
	Author    quoteAuthor
	Text      string
	Protected bool
}

// No Telegram objects/pointers are retained: edits cannot race with rendering.
type quoteSource struct {
	ChatID       int64
	ID, ThreadID int
	Author       quoteAuthor
	Text         string
	Context      quoteContext
	Unavailable  bool
	Protected    bool
	Seen         time.Time
}

func quoteAuthorOf(msg *telego.Message) quoteAuthor {
	user := func(u telego.User) quoteAuthor {
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name == "" && u.Username == "" {
			name = "Участник"
		}
		return quoteAuthor{UserID: u.ID, Name: quoteCleanText(name, 80), Username: u.Username}
	}
	switch origin := msg.ForwardOrigin.(type) {
	case *telego.MessageOriginUser:
		return user(origin.SenderUser)
	case *telego.MessageOriginHiddenUser:
		// Do not try to resolve the hidden sender by a matching name/username.
		return quoteAuthor{Name: "Скрытый автор"}
	case *telego.MessageOriginChat:
		return quoteAuthor{Name: quoteCleanText(origin.SenderChat.Title, 80), ChatID: origin.SenderChat.ID, Username: origin.SenderChat.Username}
	case *telego.MessageOriginChannel:
		return quoteAuthor{Name: quoteCleanText(origin.Chat.Title, 80), ChatID: origin.Chat.ID, Username: origin.Chat.Username}
	}
	if msg.SenderChat != nil {
		return quoteAuthor{Name: quoteCleanText(msg.SenderChat.Title, 80), ChatID: msg.SenderChat.ID, Username: msg.SenderChat.Username}
	}
	if msg.From != nil {
		return user(*msg.From)
	}
	return quoteAuthor{Name: "Неизвестный автор"}
}

func quoteCleanText(text string, limit int) string {
	var out strings.Builder
	n := 0
	for _, r := range text {
		// Remove controls and bidi overrides, but retain line breaks and ZWJ.
		if r == '\t' {
			r = ' '
		}
		if (unicode.IsControl(r) && r != '\n') || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			continue
		}
		if n >= limit {
			out.WriteRune('…')
			break
		}
		out.WriteRune(r)
		n++
	}
	return strings.TrimSpace(out.String())
}

func quoteMessageBody(msg *telego.Message) string {
	if msg.Text != "" {
		return quoteCleanText(msg.Text, 4096)
	}
	kind := ""
	switch {
	case len(msg.Photo) > 0:
		kind = "Фото"
	case msg.Sticker != nil:
		kind = "Стикер"
	case msg.Animation != nil:
		kind = "GIF"
	case msg.Video != nil:
		kind = "Видео"
	case msg.VideoNote != nil:
		kind = "Видеосообщение"
	case msg.Voice != nil:
		kind = "Голосовое сообщение"
	case msg.Audio != nil:
		kind = "Аудио"
	case msg.Document != nil:
		kind = "Документ"
	}
	if kind == "" {
		return ""
	}
	return strings.TrimSpace("[" + kind + "]\n" + quoteCleanText(msg.Caption, 4096))
}

func quoteSourceOf(msg *telego.Message, now time.Time) quoteSource {
	source := quoteSource{ChatID: msg.Chat.ID, ID: msg.MessageID, ThreadID: msg.MessageThreadID, Author: quoteAuthorOf(msg), Text: quoteMessageBody(msg), Seen: now}
	source.Unavailable = source.Text == ""
	source.Protected = msg.HasProtectedContent || msg.Chat.HasProtectedContent
	if reply := msg.ReplyToMessage; reply != nil && (reply.Chat.ID == 0 || reply.Chat.ID == msg.Chat.ID) && reply.MessageThreadID == msg.MessageThreadID {
		source.Context = quoteContext{ID: reply.MessageID, Author: quoteAuthorOf(reply), Text: quoteCleanText(quoteMessageBody(reply), 140), Protected: reply.HasProtectedContent || reply.Chat.HasProtectedContent}
	}
	return source
}

type quoteRateKey struct{ ChatID, UserID int64 }

type quoteHistory struct {
	mu        sync.Mutex
	messages  []quoteSource
	cooldowns map[quoteRateKey]time.Time
}

var quoteRecent quoteHistory

func (history *quoteHistory) prune(now time.Time) {
	kept := history.messages[:0]
	for _, source := range history.messages {
		if now.Sub(source.Seen) < 15*time.Minute {
			kept = append(kept, source)
		}
	}
	clear(history.messages[len(kept):])
	history.messages = kept
	for key, at := range history.cooldowns {
		if now.Sub(at) >= 5*time.Second {
			delete(history.cooldowns, key)
		}
	}
}

func (history *quoteHistory) put(source quoteSource, now time.Time) {
	if source.ID <= 0 {
		return
	}
	history.mu.Lock()
	defer history.mu.Unlock()
	history.prune(now)
	for i, old := range history.messages {
		if old.ChatID == source.ChatID && old.ID == source.ID {
			history.messages = append(history.messages[:i], history.messages[i+1:]...)
			break
		}
	}
	// This bot has one configured chat; a global cap also bounds accidental use.
	if len(history.messages) >= 256 {
		copy(history.messages, history.messages[1:])
		history.messages = history.messages[:255]
	}
	history.messages = append(history.messages, source)
}

func (history *quoteHistory) forget(chatID int64, id int, now time.Time) {
	history.put(quoteSource{ChatID: chatID, ID: id, Seen: now, Unavailable: true}, now)
}

func (history *quoteHistory) collect(msg *telego.Message, count int, now time.Time) ([]quoteSource, error) {
	if count < 1 || count > 10 {
		return nil, errors.New("число сообщений: 1…10")
	}
	anchor := msg.ReplyToMessage
	if anchor == nil {
		return nil, errors.New("отправьте /q ответом на сообщение; /q help — справка")
	}
	if (anchor.Chat.ID != 0 && anchor.Chat.ID != msg.Chat.ID) || anchor.MessageThreadID != msg.MessageThreadID || anchor.MessageID <= 0 || anchor.MessageID >= msg.MessageID {
		return nil, errors.New("нужен ответ на более раннее сообщение в этом чате и теме")
	}
	first := quoteSourceOf(anchor, now)
	first.ChatID = msg.Chat.ID
	history.mu.Lock()
	defer history.mu.Unlock()
	history.prune(now)
	var later []quoteSource
	for _, source := range history.messages {
		if source.ChatID != msg.Chat.ID {
			continue
		}
		if source.ID == anchor.MessageID {
			// A cached snapshot must not drop a protection flag on the current reply.
			source.Protected = source.Protected || first.Protected
			if source.Context.ID == first.Context.ID {
				source.Context.Protected = source.Context.Protected || first.Context.Protected
			}
			first = source
		}
		if source.ThreadID == msg.MessageThreadID && source.ID > anchor.MessageID && source.ID < msg.MessageID && !source.Unavailable {
			later = append(later, source)
		}
	}
	if first.Unavailable {
		return nil, errors.New("сообщение удалено или не содержит поддерживаемого текста/медиа")
	}
	if count > 1 && (anchor.Date <= 0 || now.Unix()-anchor.Date >= 15*60) {
		return nil, errors.New("для нескольких сообщений отметка должна быть младше 15 минут")
	}
	sort.Slice(later, func(i, j int) bool { return later[i].ID < later[j].ID })
	if len(later) < count-1 {
		return nil, fmt.Errorf("в этой теме известно только %d из %d сообщений; уменьшите число или используйте /q", len(later)+1, count)
	}
	result := append([]quoteSource{first}, later[:count-1]...)
	// Also refresh cached reply previews: an edit/deletion of the parent must
	// not leave its old text visible through another message's context block.
	for i := range result {
		if result[i].Context.ID <= 0 {
			continue
		}
		for _, parent := range history.messages {
			if parent.ChatID != msg.Chat.ID || parent.ID != result[i].Context.ID {
				continue
			}
			if parent.Unavailable || parent.ThreadID != msg.MessageThreadID {
				result[i].Context = quoteContext{}
			} else {
				result[i].Context.Author = parent.Author
				result[i].Context.Text = quoteCleanText(parent.Text, 140)
				result[i].Context.Protected = result[i].Context.Protected || parent.Protected
			}
			break
		}
	}
	return result, nil
}

func (history *quoteHistory) claim(chatID, userID int64, now time.Time) bool {
	history.mu.Lock()
	defer history.mu.Unlock()
	history.prune(now)
	if history.cooldowns == nil {
		history.cooldowns = make(map[quoteRateKey]time.Time)
	}
	key := quoteRateKey{chatID, userID}
	if at, ok := history.cooldowns[key]; ok && now.Sub(at) < 5*time.Second {
		return false
	}
	history.cooldowns[key] = now
	return true
}

func rememberQuoteMessage(msg *telego.Message, now time.Time) {
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	text := normalizeIrisCommand(msg.Text, username)
	// Do not archive commands (especially bearer cheque codes) in the quote cache.
	if irisExtensionKey(text) != "" || identifyCommandKey(strings.ToLower(text), strings.ToLower(firstField(text))) != "" || firstField(text) == "привязать" {
		quoteRecent.forget(msg.Chat.ID, msg.MessageID, now)
		return
	}
	quoteRecent.put(quoteSourceOf(msg, now), now)
}

func quotePreferences(database *sql.DB, chatID, userID int64) (string, bool, error) {
	color, hidden := "#202c33", false
	err := database.QueryRow(`SELECT color,hidden FROM quote_preferences WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&color, &hidden)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return color, hidden, err
}

func anonymizeQuoteSources(database *sql.DB, chatID int64, sources []quoteSource) ([]quoteSource, error) {
	out := append([]quoteSource(nil), sources...)
	anonymize := func(author *quoteAuthor) error {
		if author.UserID == 0 {
			return nil
		}
		_, hidden, err := quotePreferences(database, chatID, author.UserID)
		if err != nil {
			return err
		}
		if hidden {
			*author = quoteAuthor{Name: "Аноним"}
		}
		return nil
	}
	for i := range out {
		if err := anonymize(&out[i].Author); err != nil {
			return nil, err
		}
		if err := anonymize(&out[i].Context.Author); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func handleQuote(bot *telego.Bot, msg *telego.Message, text, key string) error {
	parts := strings.Fields(strings.ToLower(text))
	if len(parts) == 0 {
		return errors.New("/q help — справка")
	}
	if key == "quote_privacy" {
		if msg.SenderChat != nil {
			return errors.New("настройка личная: отправьте команду от своего аккаунта, не от имени чата")
		}
		if len(parts) > 2 {
			return errors.New("/privacy on; /privacy off; /hidden")
		}
		_, hidden, err := quotePreferences(db, msg.Chat.ID, msg.From.ID)
		if err != nil {
			return err
		}
		if len(parts) == 1 && parts[0] == "privacy" {
			state := "выключена"
			if hidden {
				state = "включена"
			}
			sendQuoteText(bot, msg, "Анонимизация имени в новых цитатах этого чата: "+state+".\n/privacy on — включить; /privacy off — выключить. Уже отправленные цитаты не изменяются; имена внутри текста не скрываются.")
			return nil
		}
		if len(parts) == 1 {
			hidden = !hidden
		} else {
			switch parts[1] {
			case "on":
				hidden = true
			case "off":
				hidden = false
			default:
				return errors.New("/privacy on; /privacy off; /hidden")
			}
		}
		_, err = db.Exec(`INSERT INTO quote_preferences(chat_id,user_id,hidden) VALUES(?,?,?) ON CONFLICT(chat_id,user_id) DO UPDATE SET hidden=excluded.hidden`, msg.Chat.ID, msg.From.ID, hidden)
		if err != nil {
			return err
		}
		state := "выключена"
		if hidden {
			state = "включена"
		}
		sendQuoteText(bot, msg, "Анонимизация имени в новых цитатах этого чата: "+state+". Уже отправленные цитаты не изменяются; имена внутри текста не скрываются.")
		return nil
	}
	if key == "quote_color" {
		if msg.SenderChat != nil {
			return errors.New("настройка личная: отправьте команду от своего аккаунта, не от имени чата")
		}
		if len(parts) != 2 {
			return errors.New("/qcolor {#RRGGBB|black|white|blue|red|green|purple|reset} — свой цвет")
		}
		color, ok := parseQuoteColor(parts[1])
		if parts[1] == "reset" {
			color, ok = "#202c33", true
		}
		if !ok {
			return errors.New("неизвестный цвет; используйте #RRGGBB или /qcolor reset")
		}
		if _, err := db.Exec(`INSERT INTO quote_preferences(chat_id,user_id,color) VALUES(?,?,?) ON CONFLICT(chat_id,user_id) DO UPDATE SET color=excluded.color`, msg.Chat.ID, msg.From.ID, color); err != nil {
			return err
		}
		sendQuoteText(bot, msg, "Цвет ваших цитат в этом чате: "+color)
		return nil
	}
	if len(parts) == 2 && (parts[1] == "help" || parts[1] == "помощь") {
		sendQuoteText(bot, msg, quoteHelp)
		return nil
	}
	options, err := parseQuoteOptions(text)
	if err != nil {
		return err
	}
	sources, err := quoteRecent.collect(msg, options.Count, time.Now())
	if err != nil {
		return err
	}
	sources, err = anonymizeQuoteSources(db, msg.Chat.ID, sources)
	if err != nil {
		return err
	}
	if options.Color == "" {
		options.Color, _, err = quotePreferences(db, msg.Chat.ID, msg.From.ID)
		if err != nil {
			return err
		}
	}
	if !quoteRecent.claim(msg.Chat.ID, msg.From.ID, time.Now()) {
		return errors.New("цитаты можно создавать раз в 5 секунд")
	}
	select {
	case imgGenChan <- struct{}{}:
		defer func() { <-imgGenChan }()
	default:
		return errors.New("генератор изображений занят; попробуйте позже")
	}
	// Only load photos after applying privacy and acquiring the render slot.
	data, err := renderQuoteWithAvatars(sources, options, loadQuoteAvatars(bot, sources))
	if err != nil {
		return err
	}
	reply := &telego.ReplyParameters{MessageID: msg.MessageID, ChatID: tu.ID(msg.Chat.ID)}
	thread := 0
	if msg.IsTopicMessage {
		thread = msg.MessageThreadID
	}
	protect := msg.Chat.HasProtectedContent
	for _, source := range sources {
		protect = protect || source.Protected || (options.Context && source.Context.Text != "" && source.Context.Protected)
	}
	switch options.Format {
	case "p":
		_, err = bot.SendPhoto(&telego.SendPhotoParams{ChatID: tu.ID(msg.Chat.ID), MessageThreadID: thread, Photo: tu.File(namedReader{Reader: bytes.NewReader(data), name: "quote.png"}), ReplyParameters: reply, ProtectContent: protect})
	case "i":
		_, err = bot.SendDocument(&telego.SendDocumentParams{ChatID: tu.ID(msg.Chat.ID), MessageThreadID: thread, Document: tu.File(namedReader{Reader: bytes.NewReader(data), name: "quote.png"}), ReplyParameters: reply, ProtectContent: protect})
	default:
		_, err = bot.SendSticker(&telego.SendStickerParams{ChatID: tu.ID(msg.Chat.ID), MessageThreadID: thread, Sticker: tu.File(namedReader{Reader: bytes.NewReader(data), name: "quote.webp"}), ReplyParameters: reply, ProtectContent: protect})
	}
	if err != nil {
		return errors.New("Telegram не подтвердил отправку цитаты; проверьте права бота отправлять стикеры/изображения/файлы")
	}
	return nil
}

func sendQuoteText(bot *telego.Bot, msg *telego.Message, text string) {
	thread := 0
	if msg.IsTopicMessage {
		thread = msg.MessageThreadID
	}
	_, _ = bot.SendMessage(&telego.SendMessageParams{ChatID: tu.ID(msg.Chat.ID), MessageThreadID: thread, Text: text, ReplyParameters: &telego.ReplyParameters{MessageID: msg.MessageID, ChatID: tu.ID(msg.Chat.ID)}})
}
