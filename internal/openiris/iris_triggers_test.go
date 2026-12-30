package openiris

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func TestIrisTriggerParsingAndSafety(t *testing.T) {
	for _, text := range []string{
		"+триггер стикеры 0\nВарн / Запрет стикеров", "+триггер варнлимит 1\nМут час / Лимит!", "+триггер ссылки\nban 2 дня / URL\nмут 1 час\nкик", "+триггер русская рулетка 1\nВарн неделя",
	} {
		trigger, err := parseIrisTrigger(text)
		if err != nil || trigger.Event == "" || len(trigger.Actions) == 0 {
			t.Errorf("%q: %+v %v", text, trigger, err)
		}
	}
	for _, text := range []string{
		"+триггер стикеры", "+триггер неизвестно\nбан", "+триггер стикеры 6\nбан", "+триггер стикеры -1\nбан", "+триггер стикеры\nбан @user", "+триггер стикеры\nбан 10", "+триггер стикеры\nбиржа выпуск 100 20", "+триггер варнлимит\nварн", "+триггер стикеры\nкик 2 минуты", "+триггер стикеры\nмут 1 секунда", "+триггер стикеры\nбан 366 дней", "+триггер стикеры\nбан\nмут\nварн\nкик",
	} {
		if _, err := parseIrisTrigger(text); err == nil {
			t.Errorf("unsafe trigger accepted: %q", text)
		}
	}
}

func TestIrisFiltersEntityLinksAndUnicode(t *testing.T) {
	irisUseTestDB(t)
	for _, tc := range []struct{ input, want string }{
		{"https://example.org/a", "сайты"}, {"example.org/a", "сайты"}, {"https://user:password@example.org/a", "сайты"}, {"https://t.me/+Invite", "чаты"}, {"telegram.me/joinchat/Invite", "чаты"}, {"https://t.me/example", "теги"}, {"tg://join?invite=Invite", "чаты"}, {"tg://resolve?domain=example", "теги"}, {"tg://user?id=20", "теги"},
	} {
		normalized := normalizeIrisFilterURL(tc.input)
		if got := irisURLFilterKind(normalized); got != tc.want {
			t.Errorf("%q => %q => %q want %q", tc.input, normalized, got, tc.want)
		}
	}
	msg := &telego.Message{From: &telego.User{ID: 20}, Caption: "😀 ссылка @someuser", CaptionEntities: []telego.MessageEntity{
		{Type: telego.EntityTypeTextLink, Offset: 3, Length: 6, URL: "https://hidden.example/path"},
		{Type: telego.EntityTypeMention, Offset: utf16Len("😀 ссылка "), Length: 9},
		{Type: telego.EntityTypeURL, Offset: -1, Length: 4},
	}}
	links := irisMessageURLs(msg)
	if len(links) != 2 || links[0] != "https://hidden.example/path" || links[1] != "https://t.me/someuser" {
		t.Fatalf("caption URLs: %v", links)
	}
	filter := map[string]irisFilter{"сайты": {AdminID: 10}}
	if event, _, err := detectIrisFilterEvent(msg, filter, time.Now()); err != nil || event != "сайты" {
		t.Fatalf("hidden link ignored: %q %v", event, err)
	}
	for _, tc := range []struct {
		text string
		want bool
	}{{"ПРИВЕТ!!!", true}, {"привет", false}, {"ABCD", false}, {"АБВГд", true}, {"😀 12345", false}} {
		msg.Text = tc.text
		msg.Caption = ""
		msg.Entities = nil
		event, _, err := detectIrisFilterEvent(msg, map[string]irisFilter{"капс": {Param1: 80, Param2: 5}}, time.Now())
		if err != nil || (event == "капс") != tc.want {
			t.Errorf("caps %q: %q %v", tc.text, event, err)
		}
	}
}

func TestIrisFilterSettingsAndAllowlist(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,1,5),(20,1,0)`); err != nil {
		t.Fatal(err)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	msg := &telego.Message{Chat: telego.Chat{ID: 1}, From: &telego.User{ID: 10}}
	for _, text := range []string{"-ссылки", "-гс", "-капс 75 8", "-стикеры 3", "+медленный режим 3 30", "-гостевые боты", "-маты", "+гостьбот @allowed_bot", "разрешить ссылку https://example.org/ok"} {
		if !dispatchIrisText(bot, msg, text) {
			t.Fatalf("not routed: %s", text)
		}
	}
	filters, err := loadIrisMessageFilters(1)
	if err != nil || len(filters) != 9 {
		t.Fatalf("filters=%v err=%v messages=%v", filters, err, api.Texts)
	}
	if filters["капс"].Param1 != 75 || filters["мр"].Param2 != 30 {
		t.Fatal("filter parameters lost")
	}
	user := &telego.Message{Chat: msg.Chat, From: &telego.User{ID: 20}, Text: "https://example.org/ok"}
	if event, _, err := detectIrisFilterEvent(user, filters, time.Now()); err != nil || event != "" {
		t.Fatalf("allowed URL rejected: %q %v", event, err)
	}
	user.Text = "https://example.org/other"
	if event, _, err := detectIrisFilterEvent(user, filters, time.Now()); err != nil || event != "сайты" {
		t.Fatalf("non-exact allowlist: %q %v", event, err)
	}
	user.Text = ""
	user.ViaBot = &telego.User{Username: "allowed_bot"}
	if event, _, err := detectIrisFilterEvent(user, filters, time.Now()); err != nil || event != "" {
		t.Fatalf("allowed bot: %q %v", event, err)
	}
	if err := handleIrisTriggerSettings(bot, msg, "-гостевой бот @allowed_bot"); err != nil {
		t.Fatal(err)
	}
	if event, _, err := detectIrisFilterEvent(user, filters, time.Now()); err != nil || event != "гостевые боты" {
		t.Fatalf("blocked bot: %q %v", event, err)
	}
	for _, text := range []string{"+ссылки", "+гс", "+капс", "+стикеры", "-медленный режим", "+гостевые боты", "+маты"} {
		if err := handleIrisTriggerSettings(bot, msg, text); err != nil {
			t.Fatal(text, err)
		}
	}
	if filters, err := loadIrisMessageFilters(1); err != nil || len(filters) != 0 {
		t.Fatalf("filter disable: %v %v", filters, err)
	}
	for _, text := range []string{"-капс 101", "-капс 75 0", "-стикеры 0", "+медленный режим 0 30", "+медленный режим 3 -1", "-гс garbage"} {
		if err := handleIrisTriggerSettings(bot, msg, text); err == nil {
			t.Errorf("bad filter accepted: %q", text)
		}
	}
}

func TestIrisStickerStreakAndSlowMode(t *testing.T) {
	irisUseTestDB(t)
	now := time.Now()
	msg := &telego.Message{Chat: telego.Chat{ID: 1}, From: &telego.User{ID: 20}, Sticker: &telego.Sticker{}}
	filters := map[string]irisFilter{"стикеры": {Param1: 3, AdminID: 10}}
	for id := 1; id <= 3; id++ {
		msg.MessageID = id
		event, _, err := detectIrisFilterEvent(msg, filters, now)
		if err != nil || (event == "стикеры") != (id == 3) {
			t.Fatalf("sticker #%d: %q %v", id, event, err)
		}
	}
	msg.MessageID = 4
	msg.Sticker = nil
	if _, _, err := detectIrisFilterEvent(msg, filters, now); err != nil {
		t.Fatal(err)
	}
	msg.MessageID = 5
	msg.Sticker = &telego.Sticker{}
	if event, _, err := detectIrisFilterEvent(msg, filters, now); err != nil || event != "" {
		t.Fatalf("streak not reset: %q %v", event, err)
	}
	filters = map[string]irisFilter{"мр": {Param1: 2, Param2: 30, AdminID: 10}}
	msg.From.ID = 30
	msg.Sticker = nil
	for id := 10; id <= 12; id++ {
		msg.MessageID = id
		event, _, err := detectIrisFilterEvent(msg, filters, now)
		if err != nil || (event == "мр") != (id == 12) {
			t.Fatalf("slow mode #%d: %q %v", id, event, err)
		}
	}
	msg.MessageID = 13
	if event, _, err := detectIrisFilterEvent(msg, filters, now.Add(31*time.Second)); err != nil || event != "" {
		t.Fatalf("rate window did not expire: %q %v", event, err)
	}
}

func TestIrisTriggersEnforcementAndAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, status               string
		rank, authorRank, priority int
		left, fail                 bool
		want                       bool
	}{
		{"member", "member", 0, 5, 0, false, false, true}, {"api-failure", "member", 0, 5, 0, false, true, true}, {"protected-admin", "administrator", 0, 5, 0, false, false, false}, {"protected-moderator", "member", 1, 5, 0, false, false, false}, {"explicit-priority", "member", 1, 5, 1, false, false, true}, {"demoted-author", "member", 0, 0, 0, false, false, false}, {"departed-author", "member", 0, 5, 0, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,?),(20,-100123,?)`, tc.authorRank, tc.rank); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Exec(`INSERT INTO iris_filters VALUES (-100123,'гс',1,0,0,10)`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Exec(`INSERT INTO iris_triggers VALUES (-100123,'гс',?,10,'[{"Command":"мут","Duration":600000000000,"Reason":"test"}]')`, tc.priority); err != nil {
				t.Fatal(err)
			}
			api := &irisAutomationAPI{Status: map[int64]string{20: tc.status}}
			if tc.left {
				api.Status[10] = "left"
			}
			if tc.fail {
				api.Fail = "restrictChatMember"
			}
			bot := irisAutomationBot(t, api)
			msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 20, FirstName: "User"}, MessageID: 100, Voice: &telego.Voice{}}
			if got := processIrisMessageFilters(bot, msg); got != tc.want {
				t.Fatalf("blocked=%t want %t", got, tc.want)
			}
			if tc.want {
				processIrisMessageFilters(bot, msg)
			}
			wantCalls := 0
			if tc.want {
				wantCalls = 1
			}
			if api.Calls["restrictChatMember"] != wantCalls || api.Calls["deleteMessage"] != wantCalls {
				t.Fatalf("calls=%v", api.Calls)
			}
			if tc.want {
				var status string
				if err := database.QueryRow(`SELECT status FROM iris_trigger_runs`).Scan(&status); err != nil || (status == "failed") != tc.fail {
					t.Fatalf("run status %q err=%v", status, err)
				}
			}
		})
	}
}

func TestIrisWarnLimitCustomTrigger(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{true: "failure", false: "success"}[fail], func(t *testing.T) {
			database := irisUseTestDB(t)
			irisUseTestConfig(t, func(cfg *appConfig) { cfg.Chat.WarnLimit = 1; cfg.Chat.WarnAction = moderationActionBan })
			if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,5),(20,-100123,0)`); err != nil {
				t.Fatal(err)
			}
			api := &irisAutomationAPI{}
			if fail {
				api.Fail = "restrictChatMember"
			}
			bot := irisAutomationBot(t, api)
			msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 10}}
			if !dispatchIrisText(bot, msg, "+триггер варнлимит\nмут 1 час / Custom limit") {
				t.Fatal("not routed")
			}
			target := &targetUser{id: 20, inChat: true, html: "User"}
			out, ok := issueIrisWarning(bot, msg, target, 0, "reason")
			if ok == fail || api.Calls["restrictChatMember"] != 1 || api.Calls["banChatMember"] != 0 {
				t.Fatalf("ok=%t calls=%v out=%s", ok, api.Calls, out)
			}
			var count int
			if err := database.QueryRow(`SELECT COUNT(*) FROM warns`).Scan(&count); err != nil || (count > 0) != fail {
				t.Fatalf("warn retention=%d err=%v", count, err)
			}
		})
	}
}

func TestIrisConcurrentTriggerClaim(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	irisUseTestConfig(t, nil)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,5),(20,-100123,0)`); err != nil {
		t.Fatal(err)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 10}}
	if err := handleIrisTriggerSettings(bot, msg, "-гс"); err != nil {
		t.Fatal(err)
	}
	msg = &telego.Message{Chat: msg.Chat, From: &telego.User{ID: 20}, MessageID: 50, Voice: &telego.Voice{}}
	var wg sync.WaitGroup
	var blocked atomic.Int64
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if processIrisMessageFilters(bot, msg) {
				blocked.Add(1)
			}
		}()
	}
	wg.Wait()
	if blocked.Load() != 8 || api.Calls["deleteMessage"] != 1 {
		t.Fatalf("claims=%d calls=%v", blocked.Load(), api.Calls)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM warns`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("duplicate warnings=%d err=%v", count, err)
	}
	for _, text := range api.Texts {
		if strings.Contains(text, "❌") {
			t.Fatalf("unexpected failure: %s", text)
		}
	}
}

func TestIrisFilterCommandPrefixCannotBypassAndEditsDoNotReplay(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,5),(20,-100123,0)`); err != nil {
		t.Fatal(err)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	admin := &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: 10}}
	if err := handleIrisTriggerSettings(bot, admin, "-сайты"); err != nil {
		t.Fatal(err)
	}
	user := &telego.Message{Chat: admin.Chat, From: &telego.User{ID: 20}, MessageID: 101, Text: "-сайты\nhttps://evil.example/"}
	if !processIrisMessageFilters(bot, user) || api.Calls["deleteMessage"] != 1 {
		t.Fatalf("prefix bypassed filter: %v", api.Calls)
	}
	oldAllowed := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = oldAllowed })
	user.MessageID = 102
	user.Text = "https://evil.example/edited"
	handleIrisEditedMessage(bot, telego.Update{EditedMessage: user})
	if api.Calls["deleteMessage"] != 2 {
		t.Fatal("edited URL escaped filter")
	}
	admin.Text = "наградить 1 20\nEdited command must not run"
	admin.MessageID = 103
	handleIrisEditedMessage(bot, telego.Update{EditedMessage: admin})
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("edited command replayed: %d %v", count, err)
	}
}

func TestIrisTriggerCannotEscalateAuthorPermissions(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, func(cfg *appConfig) {
		cfg.Chat.WarnLimit = 1
		cfg.Chat.WarnAction = moderationActionBan
		cfg.CommandSettings["warn"] = commandSettingConfig{Enabled: true, MinRank: 1}
	})
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,4),(20,-100123,0)`); err != nil {
		t.Fatal(err)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 10}}
	if err := handleIrisTriggerSettings(bot, msg, "-гостевые боты"); err == nil {
		t.Fatal("enabled default ban without access to ban")
	}
	if err := handleIrisTriggerSettings(bot, msg, "+триггер гс\nбан"); err == nil {
		t.Fatal("saved privileged action without access")
	}
	if err := handleIrisTriggerSettings(bot, msg, "+триггер гс 5\nварн"); err == nil {
		t.Fatal("priority exceeded author rank")
	}
	if err := handleIrisTriggerSettings(bot, msg, "-гс"); err != nil {
		t.Fatal("allowed warn rejected:", err)
	}
	out, ok := issueIrisWarning(bot, msg, &targetUser{id: 20, inChat: true, html: "User"}, 0, "test")
	if ok || api.Calls["banChatMember"] != 0 {
		t.Fatalf("warn escalated to unauthorized ban: ok=%t out=%q calls=%v", ok, out, api.Calls)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM warns`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("warnings lost: %d %v", count, err)
	}
}
