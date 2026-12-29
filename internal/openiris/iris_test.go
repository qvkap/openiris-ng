package openiris

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func irisTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "iris.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { database.Close() })
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	return database
}

func irisUseTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database := irisTestDB(t)
	old := db
	db = database
	t.Cleanup(func() { db = old })
	for _, query := range []string{
		`CREATE TABLE users(user_id INTEGER, chat_id INTEGER, username TEXT, first_name TEXT, nickname TEXT, vip_emoji TEXT, is_vip BOOLEAN DEFAULT 0, rank INTEGER DEFAULT 0, balance INTEGER DEFAULT 0, last_farm_time TEXT, join_date TEXT, PRIMARY KEY(user_id, chat_id))`,
		`CREATE TABLE warns(id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER, user_id INTEGER, admin_id INTEGER, reason TEXT, expires_at TEXT)`,
		`CREATE TABLE moderation_actions(id INTEGER PRIMARY KEY, chat_id INTEGER, user_id INTEGER, username TEXT, display_name TEXT, action_type TEXT, status TEXT, reason TEXT, admin_id INTEGER, created_at TEXT, updated_at TEXT, until_at TEXT, last_error TEXT)`,
	} {
		if _, err := database.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func irisTestBot(t *testing.T, handler http.HandlerFunc) *telego.Bot {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	bot, err := telego.NewBot("123456789:"+strings.Repeat("a", 35), telego.WithAPIServer(server.URL), telego.WithHTTPClient(server.Client()), telego.WithDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return bot
}

func TestIrisNormalization(t *testing.T) {
	cases := map[string]string{
		"/ban@OpenIris 2 дня @User\nСПАМ": "бан 2 дня @User\nСПАМ",
		"/ban@other_bot @User":            "",
		"Ирис, !warn @User\nПричина":      "варн @User\nПричина",
		"Ириска .mute @User":              "мут @User",
		"!!!модер @User":                  "+модер 3 @User",
		"!модер @User":                    "+модер @User",
		"!разжаловать меня":               "разжаловать меня",
		"!ухожу в отставку":               "разжаловать меня",
		"!снять всех":                     "снять всех",
		"-варн @User":                     "снять варн @User",
		"/доступ команд":                  "дк",
		"+Заметка Правила\n<b>Не менять РЕГИСТР!</b>": "+Заметка Правила\n<b>Не менять РЕГИСТР!</b>",
		"Ирисовый чай": "Ирисовый чай",
		"!":            "",
	}
	for input, want := range cases {
		t.Run(input, func(t *testing.T) {
			if got := normalizeIrisCommand(input, "openiris"); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestIrisEntityOffsetsAfterNormalization(t *testing.T) {
	for _, prefix := range []string{"!+правила", "Ирис, +правила", "/+правила@openiris"} {
		original := "  " + prefix + " 😀 Текст\nСтрока  "
		start := utf16Len("  " + prefix + " 😀 ")
		msg := &telego.Message{Text: original, Entities: []telego.MessageEntity{{Type: telego.EntityTypeBold, Offset: start, Length: utf16Len("Текст")}}}
		normalized := irisNormalizedMessage(msg, normalizeIrisCommand(original, "openiris"))
		got := renderRulesInput(normalized, "😀 Текст\nСтрока")
		if got != "😀 <b>Текст</b>\nСтрока" {
			t.Errorf("%q: %q", prefix, got)
		}
		if msg.Text != original || msg.Entities[0].Offset != start {
			t.Fatal("normalization mutated original Telegram message")
		}
	}
}

func TestIrisDurations(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  time.Duration
	}{
		{"2 дня", 48 * time.Hour}, {"неделя", 7 * 24 * time.Hour}, {"1 месяц", 30 * 24 * time.Hour},
		{"2 года", 2 * 365 * 24 * time.Hour}, {"1д2ч30м", 26*time.Hour + 30*time.Minute},
		{"  3 часа ", 3 * time.Hour}, {"остыть", 10 * time.Minute}, {"1 МИНУТА", time.Minute},
		{"1д мусор", 0}, {"-1 день", 0}, {"999999999999999999999 лет", 0},
		{"1000000000 лет", 0}, {"0 минут", 0}, {"вчера 1д", 0}, {"", 0},
	} {
		t.Run(tc.input, func(t *testing.T) {
			if got := parseTime(tc.input); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	duration, reason := extractDurationAndReason([]string{"2", "дня", "Флуд"}, "Без причины")
	if duration != 48*time.Hour || reason != "Флуд" {
		t.Fatalf("duration/reason = %v/%q", duration, reason)
	}
}

func TestIrisModerationTargetOrder(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id, chat_id, username) VALUES (42, -1001, 'user')`); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"бан 2 дня @user", "бан @user 2 дня", "бан 2 дня 42", "бан 2 дня https://t.me/user", "бан tg://user?id=42 2 дня"} {
		id, _, rest, _, ok := parseTargetReference(-1001, &telego.Message{}, strings.Fields(text))
		if !ok || id != 42 || parseTime(strings.Join(rest, " ")) != 48*time.Hour {
			t.Errorf("%q: id=%d rest=%v ok=%t", text, id, rest, ok)
		}
	}
	if _, _, _, _, ok := parseTargetReference(-1001, &telego.Message{}, strings.Fields("бан 2 дня")); ok {
		t.Fatal("duration count must not become a user ID")
	}
}

func TestIrisNotesIsolationAndLimits(t *testing.T) {
	database := irisTestDB(t)
	if err := initIrisSchema(database); err != nil {
		t.Fatal("migration must be idempotent:", err)
	}
	id, err := createIrisNote(database, 1, 10, "Правила", "<b>Текст</b>")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createIrisNote(database, 1, 10, "ПРАВИЛА", "Другой текст"); err == nil {
		t.Fatal("case-insensitive duplicate accepted")
	}
	note, err := findIrisNote(database, 1, "ПРАВИЛА")
	if err != nil || note.ID != id || note.Body != "<b>Текст</b>" {
		t.Fatalf("unexpected note: %+v, %v", note, err)
	}
	if _, err := findIrisNote(database, 2, fmt.Sprint(id)); err == nil {
		t.Fatal("note leaked into another chat")
	}
	for n := 1; n < 100; n++ {
		if _, err := createIrisNote(database, 1, 10, fmt.Sprintf("note%d", n), "body"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := createIrisNote(database, 1, 10, "overflow", "body"); err == nil {
		t.Fatal("101st note accepted")
	}
	if _, err := createIrisNote(database, 2, 10, "Правила", "body"); err != nil {
		t.Fatal("limit must be scoped to chat:", err)
	}
	if _, err := createIrisNote(database, 2, 10, strings.Repeat("я", 41), "body"); err == nil {
		t.Fatal("overlong Unicode title accepted")
	}
	if _, err := createIrisNote(database, 2, 10, "emoji", strings.Repeat("😀", 2001)); err == nil {
		t.Fatal("UTF-16 limit not applied")
	}
}

func TestIrisTimerPersistenceAndClaim(t *testing.T) {
	database := irisTestDB(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for n := 0; n < 5; n++ {
		if _, err := createIrisTimer(database, 1, 10, now.Add(time.Minute), now, "пинг", "{}"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := createIrisTimer(database, 1, 11, now.Add(time.Minute), now, "пинг", "{}"); err == nil {
		t.Fatal("sixth timer accepted")
	}
	if timers, err := claimIrisTimers(database, now); err != nil || len(timers) != 0 {
		t.Fatalf("early claim: %v %v", timers, err)
	}
	if _, err := database.Exec(`UPDATE iris_timers SET status = 'cancelled' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	timers, err := claimIrisTimers(database, now.Add(time.Minute))
	if err != nil || len(timers) != 4 {
		t.Fatalf("due claim: %v %v", timers, err)
	}
	if timers, err := claimIrisTimers(database, now.Add(time.Hour)); err != nil || len(timers) != 0 {
		t.Fatalf("duplicate claim: %v %v", timers, err)
	}
	for _, duration := range []time.Duration{0, time.Second, 366 * 24 * time.Hour} {
		if _, err := createIrisTimer(database, 2, 10, now.Add(duration), now, "text", "{}"); err == nil {
			t.Errorf("invalid timer duration accepted: %v", duration)
		}
	}
}

func TestIrisTimerDate(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, irisTimezone)
	for input, want := range map[string]string{
		"30.12.26 14:30": "2026-12-30 14:30", "30.12.2026 14:30": "2026-12-30 14:30",
		"11:00": "2026-12-30 11:00", "13:00": "2026-12-29 13:00", "01.01 10:00": "2027-01-01 10:00",
	} {
		got, err := parseIrisTimerDate(input, now)
		if err != nil || got.Format("2006-01-02 15:04") != want {
			t.Errorf("%q: %v %v", input, got, err)
		}
	}
	if _, err := parseIrisTimerDate("31.02.26 10:00", now); err == nil {
		t.Fatal("invalid calendar date accepted")
	}
}

func TestIrisExtensionCatalogAndBoundaries(t *testing.T) {
	for _, text := range []string{"+заметка Test\ntext", "заметки", "заметка Test", "+закладка Test", "чатбук", "-закладка 1", "таймер через 1д\nпинг", "репорт", "репортлист", "+модер 2 @user", "модер лог", "дк бан 2", "варны @user", "причина @user", "мут период 1 неделя"} {
		key := irisExtensionKey(text)
		if _, ok := commandCatalogByKey[key]; !ok {
			t.Errorf("%q has no registered permission: %q", text, key)
		}
	}
	for _, text := range []string{"заметкачто", "таймерный", "репортёр", "снять всех", "снять варн @user", "снять все варны @user"} {
		if key := irisExtensionKey(text); key != "" {
			t.Errorf("%q incorrectly intercepted by %q", text, key)
		}
	}
}

func TestIrisReversalDoesNotLieOnTelegramFailure(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id, chat_id, rank) VALUES (1, -1001, 5), (2, -1001, 0)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Format(time.RFC3339Nano)
	if _, err := database.Exec(`INSERT INTO moderation_actions(id, chat_id, user_id, action_type, status, admin_id, created_at, updated_at) VALUES (1, -1001, 2, 'ban', 'active', 1, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	var responses []string
	var responsesMu sync.Mutex
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/unbanChatMember") {
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"not enough rights"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			var params struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				t.Error(err)
			}
			responsesMu.Lock()
			responses = append(responses, params.Text)
			responsesMu.Unlock()
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-1001,"type":"supergroup"}}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"status":"member","user":{"id":2,"is_bot":false,"first_name":"User"}}}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: -1001}, From: &telego.User{ID: 1}, ReplyToMessage: &telego.Message{From: &telego.User{ID: 2}}}
	handleUnban(bot, msg, []string{"разбан"})
	var status string
	if err := database.QueryRow(`SELECT status FROM moderation_actions WHERE id = 1`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != moderationStatusActive {
		t.Fatalf("failed Telegram operation changed local status to %q", status)
	}
	responsesMu.Lock()
	defer responsesMu.Unlock()
	if len(responses) != 1 || !strings.Contains(responses[0], "Не удалось") {
		t.Fatalf("wrong response: %v", responses)
	}
}

func TestIrisDispatchStoredModules(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id, chat_id, rank) VALUES (10, -100123, 5), (20, -100123, 0)`); err != nil {
		t.Fatal(err)
	}
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-100123,"type":"supergroup"}}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"status":"member","user":{"id":20,"is_bot":false,"first_name":"User"}}}`)
	})
	chat := telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}
	admin := &telego.User{ID: 10, FirstName: "Admin"}
	user := &telego.User{ID: 20, FirstName: "User"}
	send := func(from *telego.User, text string, reply bool) {
		t.Helper()
		msg := &telego.Message{Chat: chat, From: from, Text: text, MessageID: 101}
		if reply {
			msg.ReplyToMessage = &telego.Message{Chat: chat, From: user, MessageID: 100}
		}
		if !dispatchIrisText(bot, msg, text) {
			t.Errorf("command not dispatched: %q", text)
		}
	}
	send(admin, "Ирис +заметка Правила\n<b>Без флуда</b>", false)
	note, err := findIrisNote(database, chat.ID, "правила")
	if err != nil || note.Body != "<b>Без флуда</b>" {
		t.Fatalf("creation: %+v %v", note, err)
	}
	send(user, "~заметка Правила\nHacked", false)
	note, err = findIrisNote(database, chat.ID, "правила")
	if err != nil || note.Body != "<b>Без флуда</b>" {
		t.Fatal("unprivileged edit was accepted")
	}
	send(admin, "~название заметки Правила\nНовые правила", false)
	send(admin, "текст заметки Новые правила\n<b>Без разметки</b>", false)
	note, err = findIrisNote(database, chat.ID, "новые правила")
	if err != nil || note.Body != "&lt;b&gt;Без разметки&lt;/b&gt;" {
		t.Fatalf("plain-text edit: %+v %v", note, err)
	}
	send(user, "+закладка Обсуждение", true)
	var bookmarkID int64
	if err := database.QueryRow(`SELECT id FROM iris_bookmarks WHERE chat_id = ? AND user_id = 20`, chat.ID).Scan(&bookmarkID); err != nil {
		t.Fatal(err)
	}
	send(user, fmt.Sprintf("исключить закладку %d", bookmarkID), false)
	var hidden bool
	if err := database.QueryRow(`SELECT hidden FROM iris_bookmarks WHERE id = ?`, bookmarkID).Scan(&hidden); err != nil || !hidden {
		t.Fatalf("author could not hide bookmark: %v", err)
	}
	send(user, fmt.Sprintf("-закладка %d", bookmarkID), false)
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_bookmarks`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("author could not delete bookmark: %v", err)
	}
	send(admin, "!репорт\nФлуд", true)
	send(admin, "!репорт\nФлуд снова", true)
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_reports`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("report deduplication: count=%d %v", count, err)
	}
	send(admin, "сброс репортов", false)
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_reports WHERE status = 'open'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("reports not closed: %v", err)
	}
	send(admin, "таймер через 1 минута\nпинг", false)
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_timers WHERE status = 'pending'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("timer not created: %v", err)
	}
	send(admin, "сбросить таймеры", false)
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_timers WHERE status = 'pending'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("timer not cancelled: %v", err)
	}
}

func TestIrisTimerChecksCurrentAuthorization(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id, chat_id, rank) VALUES (10, -100123, 0)`); err != nil {
		t.Fatal(err)
	}
	oldAllowed := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = oldAllowed })
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Error("unauthorized timer sent a message")
		}
		fmt.Fprint(w, `{"ok":true,"result":{"status":"member","user":{"id":10,"is_bot":false,"first_name":"User"}}}`)
	})
	snapshot, err := json.Marshal(irisTimerContext{Chat: telego.Chat{ID: -100123}, User: telego.User{ID: 10}})
	if err != nil {
		t.Fatal(err)
	}
	err = runIrisTimer(bot, irisTimer{ID: 1, ChatID: -100123, UserID: 10, Payload: "пинг", Context: string(snapshot)})
	if err == nil || !strings.Contains(err.Error(), "нет доступа") {
		t.Fatalf("timer retained revoked privileges: %v", err)
	}
}

func TestIrisFailedWarnLimitKeepsWarnings(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id, chat_id, rank) VALUES (10, -100123, 5), (20, -100123, 0)`); err != nil {
		t.Fatal(err)
	}
	appCfgMu.Lock()
	old := appCfg
	appCfg = defaultAppConfig()
	appCfg.Chat.WarnLimit = 1
	appCfg.Chat.WarnAction = moderationActionBan
	appCfgMu.Unlock()
	t.Cleanup(func() {
		appCfgMu.Lock()
		appCfg = old
		appCfgMu.Unlock()
	})
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/banChatMember") {
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"not enough rights"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-100123,"type":"supergroup"}}}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 10}, ReplyToMessage: &telego.Message{From: &telego.User{ID: 20}}}
	handleWarn(bot, msg, "варн\nФлуд", []string{"варн"})
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM warns WHERE chat_id = -100123 AND user_id = 20`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("warnings lost after failed automatic punishment: count=%d, err=%v", count, err)
	}
}

func TestIrisNotesLimitIsAtomic(t *testing.T) {
	database := irisTestDB(t)
	for n := 0; n < 96; n++ {
		if _, err := createIrisNote(database, 1, 10, fmt.Sprintf("base%d", n), "text"); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errors := make(chan error, 8)
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, err := createIrisNote(database, 1, 10, fmt.Sprintf("concurrent%d", n), "text")
			errors <- err
		}(n)
	}
	wg.Wait()
	close(errors)
	successes := 0
	for err := range errors {
		if err == nil {
			successes++
		}
	}
	if successes != 4 {
		t.Fatalf("concurrent insertion bypassed note limit: successes=%d", successes)
	}
}
