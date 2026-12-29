package openiris

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"path"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mymmrac/telego"
	"golang.org/x/image/webp"
)

func resetQuoteHistory(t *testing.T) {
	t.Helper()
	quoteRecent.mu.Lock()
	messages, cooldowns := quoteRecent.messages, quoteRecent.cooldowns
	quoteRecent.messages, quoteRecent.cooldowns = nil, nil
	quoteRecent.mu.Unlock()
	t.Cleanup(func() {
		quoteRecent.mu.Lock()
		quoteRecent.messages, quoteRecent.cooldowns = messages, cooldowns
		quoteRecent.mu.Unlock()
	})
}

func quoteTestMessage(id, thread int, text string, now time.Time) *telego.Message {
	return &telego.Message{MessageID: id, MessageThreadID: thread, IsTopicMessage: thread != 0, Date: now.Unix(), Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: 20, FirstName: "Алиса"}, Text: text}
}

func TestQuoteOptions(t *testing.T) {
	for _, tc := range []struct {
		text string
		want quoteOptions
	}{
		{"q", quoteOptions{Count: 1, Format: "webp"}},
		{"q 3 p r #aBc123", quoteOptions{Count: 3, Format: "p", Context: true, Color: "#abc123"}},
		{"цитата i white 10", quoteOptions{Count: 10, Format: "i", Color: "#f5f5f5"}},
	} {
		got, err := parseQuoteOptions(tc.text)
		if err != nil || got != tc.want {
			t.Errorf("%q = %+v %v", tc.text, got, err)
		}
	}
	for _, text := range []string{"", "q 0", "q -1", "q 11", "q 999999999999999999999999", "q 1 2", "q p i", "q blue red", "q #ff00ff00", "q #zzzzzz", "q #fff", "q s1.5", "q m", "q c", "q https://example.com", "q r r r r r r r r"} {
		if _, err := parseQuoteOptions(text); err == nil {
			t.Errorf("accepted bad options %q", text)
		}
	}
	for _, text := range []string{"qtop", "qrand", "qfind", "quotes", "qcolorful", "privacyfoo", "hiddenly"} {
		if irisExtensionKey(text) != "" {
			t.Errorf("overmatched %q", text)
		}
	}
}

func TestQuoteHistoryIsolationEditsExpiryAndLimits(t *testing.T) {
	now := time.Now()
	var history quoteHistory
	anchor := quoteTestMessage(10, 42, "Ответ", now)
	command := quoteTestMessage(100, 42, "/q 3", now)
	command.ReplyToMessage = anchor
	for _, msg := range []*telego.Message{quoteTestMessage(30, 42, "Третий", now), quoteTestMessage(20, 42, "Второй", now), quoteTestMessage(25, 9, "Другая тема", now), quoteTestMessage(101, 42, "После команды", now)} {
		history.put(quoteSourceOf(msg, now), now)
	}
	other := quoteTestMessage(21, 42, "Другой чат", now)
	other.Chat.ID = -999
	history.put(quoteSourceOf(other, now), now)
	sources, err := history.collect(command, 3, now)
	if err != nil || len(sources) != 3 || sources[1].ID != 20 || sources[2].ID != 30 {
		t.Fatalf("bad range %+v %v", sources, err)
	}
	edit := quoteTestMessage(10, 42, "Изменённый текст", now)
	history.put(quoteSourceOf(edit, now), now)
	edit.Text = "Изменение указателя после записи"
	sources, err = history.collect(command, 1, now)
	if err != nil || sources[0].Text != "Изменённый текст" {
		t.Fatalf("edit not snapshotted %+v %v", sources, err)
	}
	if _, err := history.collect(command, 4, now); err == nil {
		t.Fatal("silently returned incomplete range")
	}
	if _, err := history.collect(command, 0, now); err == nil {
		t.Fatal("accepted count=0")
	}
	history.forget(anchor.Chat.ID, anchor.MessageID, now)
	if _, err := history.collect(command, 1, now); err == nil {
		t.Fatal("deleted source quoted")
	}
	command.ReplyToMessage = quoteTestMessage(1, 42, "Старая цитата", now.Add(-time.Hour))
	if _, err := history.collect(command, 2, now); err == nil {
		t.Fatal("old multi anchor accepted")
	}
	if sources, err := history.collect(command, 1, now); err != nil || sources[0].Text != "Старая цитата" {
		t.Fatal("single reply requires history")
	}
	command.ReplyToMessage = anchor
	if _, err := history.collect(command, 3, now.Add(15*time.Minute)); err == nil {
		t.Fatal("expired sources quoted")
	}
	if len(history.messages) != 0 {
		t.Fatal("expired memory retained after cache access")
	}
	for i := 1; i <= 1000; i++ {
		history.put(quoteSourceOf(quoteTestMessage(i, 42, "text", now), now), now)
	}
	if len(history.messages) != 256 || history.messages[0].ID != 745 {
		t.Fatal("cache not bounded")
	}
	for _, mutate := range []func(*telego.Message){
		func(m *telego.Message) { m.Chat.ID = -9 },
		func(m *telego.Message) { m.MessageThreadID = 9 },
		func(m *telego.Message) { m.MessageID = 200 },
	} {
		bad := *anchor
		mutate(&bad)
		command.ReplyToMessage = &bad
		if _, err := history.collect(command, 1, now); err == nil {
			t.Fatalf("bad reply accepted %+v", bad)
		}
	}
}

func TestQuoteHistoryConcurrentCooldown(t *testing.T) {
	var history quoteHistory
	now := time.Now()
	var wg sync.WaitGroup
	var claimed atomic.Int32
	for i := 1; i <= 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			history.put(quoteSourceOf(quoteTestMessage(id, 0, "hello", now), now), now)
			if history.claim(1, 20, now) {
				claimed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if claimed.Load() != 1 || len(history.messages) != 32 {
		t.Fatalf("claims=%d messages=%d", claimed.Load(), len(history.messages))
	}
	if !history.claim(1, 21, now) || !history.claim(2, 20, now) || !history.claim(1, 20, now.Add(5*time.Second)) {
		t.Fatal("cooldown scope or expiry incorrect")
	}
}

func TestQuoteContextRefreshesWithParent(t *testing.T) {
	var history quoteHistory
	now := time.Now()
	parent := quoteTestMessage(10, 42, "старый контекст", now)
	child := quoteTestMessage(20, 42, "ответ", now)
	child.ReplyToMessage = parent
	command := quoteTestMessage(100, 42, "q r", now)
	command.ReplyToMessage = child
	history.put(quoteSourceOf(child, now), now)
	parent.Text = "новый контекст"
	history.put(quoteSourceOf(parent, now), now)
	sources, err := history.collect(command, 1, now)
	if err != nil || sources[0].Context.Text != "новый контекст" {
		t.Fatalf("stale context: %+v %v", sources, err)
	}
	history.forget(parent.Chat.ID, parent.MessageID, now)
	sources, err = history.collect(command, 1, now)
	if err != nil || sources[0].Context.Text != "" {
		t.Fatalf("deleted context leaked: %+v %v", sources, err)
	}
}

func TestQuoteAttributionMediaAndContext(t *testing.T) {
	now := time.Now()
	msg := quoteTestMessage(10, 42, "Текст", now)
	for _, tc := range []struct {
		origin telego.MessageOrigin
		author quoteAuthor
	}{
		{&telego.MessageOriginUser{SenderUser: telego.User{ID: 30, FirstName: "Боб"}}, quoteAuthor{UserID: 30, Name: "Боб"}},
		{&telego.MessageOriginHiddenUser{SenderUserName: "Секрет"}, quoteAuthor{Name: "Скрытый автор"}},
		{&telego.MessageOriginChat{SenderChat: telego.Chat{Title: "Чат"}}, quoteAuthor{Name: "Чат"}},
		{&telego.MessageOriginChannel{Chat: telego.Chat{Title: "Канал"}}, quoteAuthor{Name: "Канал"}},
	} {
		msg.ForwardOrigin = tc.origin
		if author := quoteAuthorOf(msg); author != tc.author {
			t.Errorf("bad forward author %+v want %+v", author, tc.author)
		}
	}
	msg.ForwardOrigin = nil
	msg.SenderChat = &telego.Chat{ID: -999, Title: "Анонимные админы"}
	if author := quoteAuthorOf(msg); author.UserID != 0 || author.Name != "Анонимные админы" {
		t.Fatal("fake Telegram sender user leaked")
	}
	msg.Text = ""
	msg.Photo = []telego.PhotoSize{{FileID: "never-download"}}
	msg.Caption = "Подпись <b>как текст</b>"
	if body := quoteMessageBody(msg); body != "[Фото]\nПодпись <b>как текст</b>" {
		t.Fatalf("bad media body %q", body)
	}
	msg.ReplyToMessage = quoteTestMessage(9, 42, "контекст", now)
	if source := quoteSourceOf(msg, now); source.Context.Text != "контекст" {
		t.Fatal("reply context lost")
	}
	msg.ReplyToMessage.HasProtectedContent = true
	if source := quoteSourceOf(msg, now); source.Context.Text != "контекст" || !source.Context.Protected {
		t.Fatal("protected context must be usable with protection retained")
	}
	if got := quoteCleanText("Привет\u202e\x00\tмир\n😀", 100); got != "Привет мир\n😀" {
		t.Fatalf("bad sanitization: %q", got)
	}
}

func TestQuotePrivacyAndColorPersistence(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	msg := quoteTestMessage(99, 0, "", time.Now())
	for _, text := range []string{"qcolor blue", "privacy on"} {
		if !dispatchIrisText(bot, msg, text) {
			t.Fatal("setting not handled")
		}
	}
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	color, hidden, err := quotePreferences(database, msg.Chat.ID, msg.From.ID)
	if err != nil || color != "#17365d" || !hidden {
		t.Fatalf("settings lost: %s %t %v", color, hidden, err)
	}
	original := []quoteSource{{Author: quoteAuthor{UserID: 20, Name: "Алиса", Username: "alice"}, Context: quoteContext{Author: quoteAuthor{UserID: 20, Name: "Алиса", Username: "alice"}, Text: "ответ"}, Text: "основной текст"}}
	sources, err := anonymizeQuoteSources(database, msg.Chat.ID, original)
	if err != nil || sources[0].Author != (quoteAuthor{Name: "Аноним"}) || sources[0].Context.Author != (quoteAuthor{Name: "Аноним"}) || original[0].Author.Name != "Алиса" || original[0].Author.Username != "alice" {
		t.Fatalf("privacy failed %+v %v", sources, err)
	}
	sources, err = anonymizeQuoteSources(database, -999, original)
	if err != nil || sources[0].Author.Name != "Алиса" {
		t.Fatal("privacy leaked to another chat")
	}
	if !dispatchIrisText(bot, msg, "hidden") {
		t.Fatal("privacy toggle not routed")
	}
	_, hidden, err = quotePreferences(database, msg.Chat.ID, msg.From.ID)
	if err != nil || hidden {
		t.Fatal("privacy toggle failed")
	}
	if _, err := database.Exec(`DROP TABLE quote_preferences`); err != nil {
		t.Fatal(err)
	}
	if _, err := anonymizeQuoteSources(database, msg.Chat.ID, original); err == nil {
		t.Fatal("privacy database errors must fail closed")
	}
}

func TestQuoteRenderFormatsAndWrapping(t *testing.T) {
	sources := []quoteSource{{Author: quoteAuthor{UserID: 20, Name: "Алиса"}, Text: "Привет, мир! <b>Без HTML</b>\nДлиннаяссылкабезпробеловДлиннаяссылкабезпробелов", Context: quoteContext{Author: quoteAuthor{UserID: 30, Name: "Боб"}, Text: "Контекст сообщения"}}}
	for _, format := range []string{"webp", "p", "i"} {
		data, err := renderQuote(sources, quoteOptions{Format: format, Color: "white", Context: true})
		if err != nil {
			t.Fatal(err)
		}
		var img image.Image
		if format == "webp" {
			img, err = webp.Decode(bytes.NewReader(data))
		} else {
			img, err = png.Decode(bytes.NewReader(data))
		}
		if err != nil {
			t.Fatalf("cannot decode %s: %v", format, err)
		}
		wantWidth, maxHeight := 512, 512
		if format != "webp" {
			wantWidth, maxHeight = 768, 1800
		}
		if img.Bounds().Dx() > wantWidth || img.Bounds().Dy() > maxHeight || img.Bounds().Dy() < 100 || (format == "webp" && max(img.Bounds().Dx(), img.Bounds().Dy()) != 512) {
			t.Fatalf("bad dimensions: %s %v", format, img.Bounds())
		}
		_, _, _, alpha := img.At(0, 0).RGBA()
		if alpha != 0 {
			t.Fatal("sticker margin is not transparent")
		}
	}
	regular, bold, err := quoteFontFaces(22)
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	defer bold.Close()
	for _, r := range "АлисаПриветЁй" {
		if _, ok := regular.GlyphAdvance(r); !ok {
			t.Fatalf("Cyrillic glyph missing: %c", r)
		}
	}
	for _, line := range quoteWrap(regular, strings.Repeat("😀Я", 200), 394) {
		if !utf8.ValidString(line) || quoteTextWidth(regular, line) > 394 {
			t.Fatal("bad wrapping")
		}
	}
	long := []quoteSource{{Author: quoteAuthor{Name: "Автор"}, Text: strings.Repeat("строка\n", 180)}}
	if _, err := renderQuote(long, quoteOptions{Format: "webp"}); err == nil {
		t.Fatal("overflowing sticker silently clipped")
	}
	if _, err := renderQuote([]quoteSource{{Text: strings.Repeat("я", 4097)}}, quoteOptions{Format: "p"}); err == nil {
		t.Fatal("accepted oversized input")
	}
	for _, format := range []string{"webp", "p"} {
		if _, err := renderQuote(nil, quoteOptions{Format: format}); err == nil {
			t.Fatal("empty quote accepted")
		}
	}
}

func TestQuoteMultipartRouting(t *testing.T) {
	for _, tc := range []struct{ text, method, field, extension string }{
		{"/q@openiris", "sendSticker", "sticker", ".webp"},
		{"!q p r blue", "sendPhoto", "photo", ".png"},
		{"Ирис цитата i", "sendDocument", "document", ".png"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			resetQuoteHistory(t)
			irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			oldMe := meUser
			meUser = &telego.User{Username: "openiris"}
			t.Cleanup(func() { meUser = oldMe })
			var calls int
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if path.Base(r.URL.Path) == "getUserProfilePhotos" {
					fmt.Fprint(w, `{"ok":true,"result":{"total_count":0,"photos":[]}}`)
					return
				}
				if path.Base(r.URL.Path) == "getChat" {
					fmt.Fprint(w, `{"ok":true,"result":{"id":20,"type":"private"}}`)
					return
				}
				calls++
				if path.Base(r.URL.Path) != tc.method {
					t.Errorf("unexpected method %s", r.URL.Path)
				}
				if err := r.ParseMultipartForm(4 << 20); err != nil {
					t.Error(err)
					return
				}
				defer r.MultipartForm.RemoveAll()
				if r.FormValue("chat_id") != "-100123" || r.FormValue("message_thread_id") != "42" {
					t.Errorf("wrong destination %v", r.Form)
				}
				var reply struct {
					MessageID int   `json:"message_id"`
					ChatID    int64 `json:"chat_id"`
				}
				if err := json.Unmarshal([]byte(r.FormValue("reply_parameters")), &reply); err != nil || reply.MessageID != 100 {
					t.Errorf("wrong reply %s %v", r.FormValue("reply_parameters"), err)
				}
				files := r.MultipartForm.File
				if len(files) != 1 {
					t.Errorf("unexpected files %v", files)
				}
				for _, headers := range files {
					for _, header := range headers {
						if !strings.HasSuffix(header.Filename, tc.extension) {
							t.Errorf("wrong filename %s", header.Filename)
						}
						f, err := header.Open()
						if err != nil {
							t.Error(err)
							continue
						}
						data, err := io.ReadAll(f)
						f.Close()
						if err != nil {
							t.Error(err)
						}
						if tc.extension == ".webp" {
							_, err = webp.Decode(bytes.NewReader(data))
						} else {
							_, err = png.Decode(bytes.NewReader(data))
						}
						if err != nil {
							t.Error(err)
						}
					}
				}
				if len(files[tc.field]) != 1 {
					t.Errorf("missing %s field", tc.field)
				}
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":101,"chat":{"id":-100123,"type":"supergroup"}}}`)
			})
			now := time.Now()
			msg := quoteTestMessage(100, 42, tc.text, now)
			msg.ReplyToMessage = quoteTestMessage(90, 42, "Проверка цитаты", now)
			if !dispatchIrisText(bot, msg, tc.text) || calls != 1 {
				t.Fatalf("routing failed calls=%d", calls)
			}
		})
	}
}

func TestQuoteProtectedContentRendersAndPreservesProtection(t *testing.T) {
	for _, tc := range []struct {
		name, text, method string
		protect            bool
		setup              func(*telego.Message, time.Time)
	}{
		{"ordinary", "q", "sendSticker", false, nil},
		{"protected-message", "q", "sendSticker", true, func(msg *telego.Message, now time.Time) {
			msg.ReplyToMessage.HasProtectedContent = true
		}},
		{"protected-chat", "q p", "sendPhoto", true, func(msg *telego.Message, now time.Time) {
			msg.Chat.HasProtectedContent = true
		}},
		{"protected-anchor-chat", "q i", "sendDocument", true, func(msg *telego.Message, now time.Time) {
			msg.ReplyToMessage.Chat.HasProtectedContent = true
		}},
		{"protected-cached-message", "q 2", "sendSticker", true, func(msg *telego.Message, now time.Time) {
			later := quoteTestMessage(95, 42, "защищённый текст", now)
			later.HasProtectedContent = true
			quoteRecent.put(quoteSourceOf(later, now), now)
		}},
		{"current-anchor-over-cached-flags", "q", "sendSticker", true, func(msg *telego.Message, now time.Time) {
			quoteRecent.put(quoteSourceOf(msg.ReplyToMessage, now), now)
			msg.ReplyToMessage.HasProtectedContent = true
		}},
		{"protected-context", "q r p", "sendPhoto", true, func(msg *telego.Message, now time.Time) {
			parent := quoteTestMessage(80, 42, "защищённый контекст", now)
			parent.HasProtectedContent = true
			msg.ReplyToMessage.ReplyToMessage = parent
		}},
		{"protected-parent-edit", "q r i", "sendDocument", true, func(msg *telego.Message, now time.Time) {
			parent := quoteTestMessage(80, 42, "контекст", now)
			msg.ReplyToMessage.ReplyToMessage = parent
			quoteRecent.put(quoteSourceOf(msg.ReplyToMessage, now), now)
			parent.HasProtectedContent = true
			quoteRecent.put(quoteSourceOf(parent, now), now)
		}},
		{"unused-protected-context", "q", "sendSticker", false, func(msg *telego.Message, now time.Time) {
			parent := quoteTestMessage(80, 42, "не включённый контекст", now)
			parent.HasProtectedContent = true
			msg.ReplyToMessage.ReplyToMessage = parent
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetQuoteHistory(t)
			irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			calls := 0
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if path.Base(r.URL.Path) == "getUserProfilePhotos" {
					fmt.Fprint(w, `{"ok":true,"result":{"total_count":0,"photos":[]}}`)
					return
				}
				if path.Base(r.URL.Path) == "getChat" {
					fmt.Fprint(w, `{"ok":true,"result":{"id":20,"type":"private"}}`)
					return
				}
				calls++
				if path.Base(r.URL.Path) != tc.method {
					t.Errorf("unexpected method: %s", r.URL.Path)
				}
				if err := r.ParseMultipartForm(4 << 20); err != nil {
					t.Error(err)
					return
				}
				defer r.MultipartForm.RemoveAll()
				if got := r.FormValue("protect_content") == "true"; got != tc.protect {
					t.Errorf("protection=%t want=%t", got, tc.protect)
				}
				if r.FormValue("chat_id") != "-100123" || r.FormValue("message_thread_id") != "42" {
					t.Errorf("wrong destination: %v", r.Form)
				}
				if len(r.MultipartForm.File) != 1 {
					t.Error("quote image missing")
				}
				fmt.Fprint(w, `{"ok":true,"result":{"message_id":101,"chat":{"id":-100123,"type":"supergroup"}}}`)
			})
			now := time.Now()
			msg := quoteTestMessage(100, 42, tc.text, now)
			msg.ReplyToMessage = quoteTestMessage(90, 42, "Цитата", now)
			if tc.setup != nil {
				tc.setup(msg, now)
			}
			if err := handleQuote(bot, msg, tc.text, "quote"); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("expected one quote, got %d requests", calls)
			}
		})
	}
}

func TestQuoteDisabledAndSendFailure(t *testing.T) {
	resetQuoteHistory(t)
	irisUseTestDB(t)
	irisUseTestConfig(t, func(cfg *appConfig) { cfg.CommandSettings["quote"] = commandSettingConfig{Enabled: false} })
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	now := time.Now()
	msg := quoteTestMessage(100, 0, "/q", now)
	msg.ReplyToMessage = quoteTestMessage(90, 0, "text", now)
	dispatchIrisText(bot, msg, msg.Text)
	if api.Calls["sendSticker"] != 0 || !strings.Contains(strings.Join(api.Texts, ""), "отключена") {
		t.Fatal("quote bypassed DK")
	}
	if !dispatchIrisText(bot, msg, "privacy on") {
		t.Fatal("privacy unavailable when quote disabled")
	}
	_, hidden, err := quotePreferences(db, msg.Chat.ID, msg.From.ID)
	if err != nil || !hidden {
		t.Fatal("privacy blocked by DK")
	}
	failingBot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"Forbidden"}`)
	})
	if err := handleQuote(failingBot, msg, "q", "quote"); err == nil || !strings.Contains(err.Error(), "не подтвердил") {
		t.Fatalf("false success: %v", err)
	}
}

func TestQuoteCacheExcludesCommandsAndCopiesEdits(t *testing.T) {
	resetQuoteHistory(t)
	irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	oldAllowed := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = oldAllowed })
	now := time.Now()
	for i, text := range []string{"обычный текст", "/q", "создать чек 100", "активировать чек secret", "бан 40", "привязать secret"} {
		rememberQuoteMessage(quoteTestMessage(i+1, 0, text, now), now)
	}
	var available []string
	for _, source := range quoteRecent.messages {
		if !source.Unavailable {
			available = append(available, source.Text)
		}
	}
	if !reflect.DeepEqual(available, []string{"обычный текст"}) {
		t.Fatalf("commands entered quote cache: %v", available)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	edit := quoteTestMessage(1, 0, "новый текст", now)
	handleIrisEditedMessage(bot, telego.Update{EditedMessage: edit})
	for _, source := range quoteRecent.messages {
		if source.ID == 1 && source.Text != "новый текст" {
			t.Fatal("edit not reflected")
		}
	}
	if api.Calls["sendSticker"] != 0 || api.Calls["sendMessage"] != 0 {
		t.Fatal("editing generated a quote")
	}
}
