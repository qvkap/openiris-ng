package openiris

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func TestMentionPrompt(t *testing.T) {
	for text, want := range map[string]string{
		"@Test_bot привет": "привет", " @test_BOT,Привет 👋 ": "Привет 👋",
		"@test_bot:\nкак\nдела?": "как\nдела?", "@test_bot": "",
	} {
		if got, ok := mentionPrompt(text, "test_bot"); !ok || got != want {
			t.Errorf("%q: got %q, addressed=%t", text, got, ok)
		}
	}
	for _, text := range []string{"", "привет", "@other_bot привет", "@test_bot2 привет", "@test_bot_ привет", "бан @test_bot", "/help@test_bot", "user@test_bot", "@test_bot.рф"} {
		if _, ok := mentionPrompt(text, "test_bot"); ok {
			t.Errorf("unexpected address: %q", text)
		}
	}
}

func TestMentionChatConfig(t *testing.T) {
	example, err := os.ReadFile("../../cfg.kdl.example")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cfg.kdl")
	if err := os.WriteFile(path, []byte(strings.Replace(string(example), `token ""`, `token "test"`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := resolveIrisCommandSetting("ии")
	if !ok || meta.Key != "ai_chat" || cfg.CommandSettings[meta.Key] != (commandSettingConfig{Enabled: true, MinRank: 0}) {
		t.Fatal("missing AI chat setting or ДК alias")
	}
	delete(cfg.CommandSettings, meta.Key)
	fillConfigDefaults(&cfg)
	if !cfg.CommandSettings[meta.Key].Enabled {
		t.Fatal("existing configs did not pick up the chat setting")
	}
}

func mockCompletion(w http.ResponseWriter, content, reason string) {
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": reason, "message": map[string]string{"content": content, "reasoning_content": "SECRET"}}}})
}

func TestMentionChatTelegramRoundTrip(t *testing.T) {
	irisUseTestDB(t)
	useChatGroup(t)
	irisUseTestConfig(t, nil)
	previous, me := localChat, meUser
	t.Cleanup(func() { localChat, meUser = previous, me })
	meUser = &telego.User{ID: 123, Username: "test_bot", IsBot: true}
	var requests, replies atomic.Int32
	questions := []string{"Меня зовут Ваня 😀", "Как меня зовут?", "Как дела?", "А что скажешь про Linux?"}
	gemma := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		index := int(requests.Add(1)) - 1
		var body struct {
			Model       string              `json:"model"`
			Messages    []map[string]string `json:"messages"`
			Stream      *bool               `json:"stream"`
			Template    map[string]bool     `json:"chat_template_kwargs"`
			Format      map[string]any      `json:"response_format"`
			Limit       int                 `json:"max_tokens"`
			Temperature float64             `json:"temperature"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != "iris-gemma" || body.Stream == nil || *body.Stream || !reflect.DeepEqual(body.Template, map[string]bool{"enable_thinking": false}) || body.Format["type"] != "json_schema" || body.Limit != 384 || body.Temperature != 0.1 {
			t.Errorf("unexpected inference settings: %+v", body)
		}
		if len(body.Messages) != 2 || index >= len(questions) || !reflect.DeepEqual(body.Messages[0], map[string]string{"role": "system", "content": planPrompt}) || !reflect.DeepEqual(body.Messages[1], map[string]string{"role": "user", "content": questions[index]}) {
			t.Errorf("unexpected conversation: %+v", body.Messages)
		}
		mockCompletion(w, `{"action":"answer","value":"  <b>Привет!</b>  "}`, "stop")
	}))
	defer gemma.Close()
	localChat = newMentionChat(gemma.URL + "/v1/chat/completions")
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Errorf("unexpected method: %s", r.URL.Path)
		}
		var params struct {
			Text            string `json:"text"`
			ChatID          int64  `json:"chat_id"`
			MessageThreadID int    `json:"message_thread_id"`
			Reply           *struct {
				ChatID    int64 `json:"chat_id"`
				MessageID int   `json:"message_id"`
			} `json:"reply_parameters"`
			Preview   *telego.LinkPreviewOptions `json:"link_preview_options"`
			ParseMode string                     `json:"parse_mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		index := int(replies.Add(1)) - 1
		if params.Text != "<b>Привет!</b>" || params.ParseMode != "" || params.ChatID != -100123 || params.Reply == nil || params.Reply.ChatID != params.ChatID || params.Reply.MessageID != 100+index || params.MessageThreadID != 42 || params.Preview == nil || !params.Preview.IsDisabled {
			t.Errorf("unexpected reply: %+v", params)
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":400,"chat":{"id":-100123,"type":"supergroup"}}}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: 10, FirstName: "SECRET"}, MessageThreadID: 42, IsTopicMessage: true,
		ReplyToMessage: &telego.Message{MessageID: 1, Text: "SECRET", From: &telego.User{ID: 20}}, Entities: []telego.MessageEntity{{Type: telego.EntityTypeMention, Length: 9}}}
	for i, q := range questions {
		msg.MessageID = 100 + i
		msg.Text = "@Test_bot " + q
		if i == 2 {
			msg.ReplyToMessage.From = meUser
		}
		if i == 3 {
			msg.ReplyToMessage.MessageID = 400
			msg.Text = q
			msg.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBold, Length: 1}}
		}
		handleMessage(bot, telego.Update{Message: msg})
	}
	handleIrisEditedMessage(bot, telego.Update{EditedMessage: msg})
	for _, text := range []string{"@other_bot привет", "/help@other_bot", "/unknown", "@test_bot бан 42", "@test_bot /ban 42", "@test_bot ферма", "бан", "бан это перебор"} {
		msg.Text = text
		msg.Entities = nil
		handleMessage(bot, telego.Update{Message: msg})
	}
	msg.Text = "А что скажешь про Linux?"
	for _, parent := range []*telego.Message{nil, {}, {From: &telego.User{ID: 4}}, {From: &telego.User{ID: 5, IsBot: true, Username: "test_bot"}}, {From: meUser, MessageID: 401, Text: "bridge"}, {From: meUser, MessageID: 402, Text: "ферма"}} {
		msg.ReplyToMessage = parent
		handleMessage(bot, telego.Update{Message: msg})
	}
	msg.ReplyToMessage = &telego.Message{From: meUser, MessageID: 400}
	msg.MessageThreadID++
	handleMessage(bot, telego.Update{Message: msg})
	msg.MessageThreadID--
	localChat = newMentionChat(gemma.URL + "/v1/chat/completions")
	handleMessage(bot, telego.Update{Message: msg})
	if requests.Load() != 4 || replies.Load() != 4 {
		t.Fatalf("requests=%d replies=%d", requests.Load(), replies.Load())
	}
}

func TestMentionChatParallelReplies(t *testing.T) {
	irisUseTestDB(t)
	useChatGroup(t)
	irisUseTestConfig(t, nil)
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		mockCompletion(w, `{"action":"answer","value":"Готово!"}`, "stop")
	}))
	defer server.Close()
	previous, me := localChat, meUser
	defer func() { localChat, meUser = previous, me }()
	localChat = newMentionChat(server.URL)
	localChat.replies.remember(&telego.Message{Chat: telego.Chat{ID: -100123}}, 1, time.Now())
	meUser = &telego.User{ID: 123, Username: "test_bot", IsBot: true}
	deliver := func(id int, text string) {
		msg := &telego.Message{MessageID: id, Text: text, From: &telego.User{ID: int64(id)},
			Chat:           telego.Chat{ID: -100123, Type: telego.ChatTypeGroup},
			ReplyToMessage: &telego.Message{MessageID: 1, From: meUser}}
		handleMessage(bot, telego.Update{Message: msg})
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	wg.Go(func() { deliver(10, "Скажи что-нибудь") })
	wg.Go(func() { deliver(11, "@test_bot как дела?") })
	for range 2 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("two simultaneous requests did not reach Gemma")
		}
	}
	deliver(12, "пинг")
	deliver(10, "@test_bot py print(1)")
	wg.Go(func() { deliver(13, "Как настроение?") })
	// Telegram acknowledges a third user's request while both workers are busy.
	deadline := time.Now().Add(3 * time.Second)
	for {
		api.mu.Lock()
		ready := len(api.Texts) >= 3
		api.mu.Unlock()
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no queue acknowledgement")
		}
		time.Sleep(time.Millisecond)
	}
	deliver(13, "Повтор")
	unblock()
	wg.Wait()
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(started) != 1 || len(api.Texts) != 7 || !strings.Contains(api.Texts[0], "Понг!") || !strings.Contains(api.Texts[1], "предыдущий") || !strings.Contains(api.Texts[2], "по очереди") || !strings.Contains(api.Texts[3], "предыдущий") || strings.Count(strings.Join(api.Texts, " "), "Готово!") != 3 {
		t.Fatalf("unexpected replies while busy: %v", api.Texts)
	}
}

func TestMentionChatLength(t *testing.T) {
	for _, tc := range []struct{ content, reason, want string }{
		{"Мысль. Продолжение", "stop", "Мысль. Продолжение"},
		{"Он сказал: «Привет!» Потом отвлё", "length", "Он сказал: «Привет!»\n\nДостигнут лимит ответа."},
		{"Первая. Вторая?", "length", "Первая. Вторая?\n\nДостигнут лимит ответа."},
		{"Привет всем дру", "length", "Привет всем…\n\nДостигнут лимит ответа."},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockCompletion(w, tc.content, tc.reason)
		}))
		answer, err := newMentionChat(server.URL).generate(t.Context(), irisChatPersonality, "Привет", nil)
		server.Close()
		if err != nil || answer != tc.want {
			t.Errorf("got %q, %v; want %q", answer, err, tc.want)
		}
	}
}

func TestMentionBanterSampling(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages    []struct{ Content string }
			Temperature float64
			Format      any `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 {
			t.Error("bad prompt")
			return
		}
		if strings.Contains(req.Messages[1].Content, "помоги") {
			if req.Messages[0].Content != planPrompt || req.Temperature != 0.1 || req.Format == nil {
				t.Error("help misrouted")
			}
			mockCompletion(w, `{"action":"answer","value":"Проверим журнал."}`, "stop")
			return
		}
		if req.Messages[0].Content != banterPrompt || req.Temperature != 0.75 || req.Format != nil {
			t.Error("wrong style")
		}
		mockCompletion(w, "py print(1)", "stop")
	}))
	defer s.Close()
	c := newMentionChat(s.URL)
	c.python = func(context.Context, string) string { t.Fatal("executed banter"); return "" }
	for q, want := range map[string]string{"пошути про линукс": "py print(1)", "лол, помоги, диск не работает": "Проверим журнал."} {
		if out, err := c.runJob(t.Context(), nil, textChatJob(q)); err != nil || out.text != want || out.quote != "" {
			t.Fatal(out, err)
		}
	}
}

func TestMentionChatRestrictions(t *testing.T) {
	irisUseTestConfig(t, nil)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "SECRET")
	}))
	defer server.Close()
	c := newMentionChat(server.URL)
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	msg := telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeGroup}, From: &telego.User{ID: 10}, MessageID: 10, Text: "@test_bot привет"}
	for _, modify := range []func(*telego.Message){
		func(m *telego.Message) { m.From = &telego.User{IsBot: true} },
		func(m *telego.Message) { m.SenderChat = &telego.Chat{} },
		func(m *telego.Message) { m.ForwardOrigin = &telego.MessageOriginUser{} },
		func(m *telego.Message) { m.ViaBot = &telego.User{} },
		func(m *telego.Message) { m.Text = "@test_bot" },
		func(m *telego.Message) { m.Entities = []telego.MessageEntity{{Type: telego.EntityTypeCode, Length: 9}} },
	} {
		copy := msg
		modify(&copy)
		if !c.handleMention(t.Context(), bot, &copy, "test_bot") {
			t.Fatal("direct address fell through to command dispatch")
		}
	}
	if requests.Load() != 0 || len(api.Texts) != 0 {
		t.Fatal("ignored messages generated output")
	}
	long := msg
	long.Text = "@test_bot " + strings.Repeat("😀", 501)
	c.handleMention(t.Context(), bot, &long, "test_bot")
	if requests.Load() != 0 {
		t.Fatal("queued oversized request")
	}
	c.handleMention(t.Context(), bot, &msg, "test_bot")
	appCfgMu.Lock()
	appCfg.CommandSettings["ai_chat"] = commandSettingConfig{Enabled: false}
	appCfgMu.Unlock()
	c.handleMention(t.Context(), bot, &msg, "test_bot")
	api.mu.Lock()
	defer api.mu.Unlock()
	if requests.Load() != 1 || len(c.slots) != 0 || len(api.Texts) != 3 || !strings.Contains(api.Texts[0], "1000") || !strings.Contains(api.Texts[1], "Попробуй позже") || !strings.Contains(api.Texts[2], "отключена") {
		t.Fatalf("calls=%d texts=%v", requests.Load(), api.Texts)
	}
}

func TestMentionChatNoRedirect(t *testing.T) {
	var forwarded atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded.Store(true) }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	c := newMentionChat(server.URL)
	if _, err := c.generate(t.Context(), irisChatPersonality, "Привет", nil); err == nil || forwarded.Load() {
		t.Fatal("redirect accepted")
	}
}

func TestMentionChatDeadline(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(75 * time.Millisecond)
		mockCompletion(w, "late", "stop")
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := newMentionChat(s.URL).generate(ctx, "test", "test", nil); err == nil || ctx.Err() == nil {
		t.Fatal("deadline not enforced")
	}
}
