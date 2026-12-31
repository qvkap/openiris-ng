package openiris

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func checkChatDelivery(t *testing.T, result chatResult, wantQuote string) {
	t.Helper()
	var body, quote strings.Builder
	var mu sync.Mutex
	var count int
	bot := fileTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var p struct {
			Text      string
			ParseMode string `json:"parse_mode"`
			Topic     int    `json:"message_thread_id"`
			Reply     struct {
				ID int `json:"message_id"`
			} `json:"reply_parameters"`
			Entities []telego.MessageEntity
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || p.Topic != 9 || p.Reply.ID != 24 || utf16Len(p.Text) > 4096 || p.Text == "" || p.ParseMode != "" {
			t.Errorf("bad telegram reply: %+v %v", p, err)
		}
		if len(p.Entities) == 0 {
			body.WriteString(p.Text)
		} else {
			e := p.Entities[0]
			if len(p.Entities) != 1 || e.Type != telego.EntityTypeBlockquote || e.Offset+e.Length != utf16Len(p.Text) || e.Length == 0 {
				t.Errorf("wrong quote entity: %+v", p.Entities)
			}
			if e.Offset != 0 {
				prefix := result.text[body.Len():] + "\n\n"
				if !strings.HasPrefix(p.Text, prefix) || e.Offset != utf16Len(prefix) {
					t.Error("wrong UTF-16 offset")
				}
				body.WriteString(strings.TrimSuffix(prefix, "\n\n"))
				p.Text = strings.TrimPrefix(p.Text, prefix)
			}
			quote.WriteString(p.Text)
		}
		count++
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, count+24)
	})
	var replies chatReplies
	result.send(bot, &telego.Message{MessageID: 24, IsTopicMessage: true, MessageThreadID: 9, Chat: telego.Chat{ID: -10}}, &replies)
	mu.Lock()
	defer mu.Unlock()
	for i := range count {
		if e := replies.entries[i]; e.id != 25+i || e.chat != -10 || e.topic != 9 {
			t.Fatal("untracked message part")
		}
	}
	if body.String() != result.text || quote.String() != wantQuote {
		t.Error("reply or quoted material changed in transit")
	}
}

func TestMentionReplyQuote(t *testing.T) {
	for _, result := range []chatResult{
		plainChat("<blockquote>не цитата</blockquote>"),
		{text: "Ответ 💡", quote: "if True:\n    print('😀 <&>')"},
		{text: "Python: ошибка", quote: strings.Repeat("    print('a')\n", 600)},
		{text: strings.Repeat("🧩", 3000), quote: "print('" + strings.Repeat("✅😀", 3000) + "')"},
	} {
		checkChatDelivery(t, result, result.quote)
	}
}

func TestMentionReplyLifetime(t *testing.T) {
	old := meUser
	defer func() { meUser = old }()
	meUser = &telego.User{ID: 99, IsBot: true}
	var r chatReplies
	m := &telego.Message{Chat: telego.Chat{ID: -1}, ReplyToMessage: &telego.Message{From: meUser, MessageID: 1}}
	now := time.Now()
	chatNotice("queue").send(irisAutomationBot(t, &irisAutomationAPI{}), m, &r)
	plainChat("answer").send(irisAutomationBot(t, &irisAutomationAPI{Fail: "sendMessage"}), m, &r)
	if r.next != 0 {
		t.Fatal("tracked notice or failed send")
	}
	r.remember(m, 1, now)
	if !r.matches(m, now) || r.matches(m, now.Add(24*time.Hour)) {
		t.Fatal("wrong expiry")
	}
	var wg sync.WaitGroup
	for i := range len(r.entries) {
		wg.Go(func() { r.remember(m, i+2, now); r.matches(m, now) })
	}
	wg.Wait()
	if r.matches(m, now) {
		t.Fatal("not evicted")
	}
}
