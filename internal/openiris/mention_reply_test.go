package openiris

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mymmrac/telego"
)

func checkChatDelivery(t *testing.T, result chatResult, wantQuote string) {
	t.Helper()
	var body, quote strings.Builder
	var mu sync.Mutex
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
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":25}}`)
	})
	result.send(bot, &telego.Message{MessageID: 24, IsTopicMessage: true, MessageThreadID: 9, Chat: telego.Chat{ID: -10}})
	mu.Lock()
	defer mu.Unlock()
	if body.String() != result.text || quote.String() != wantQuote {
		t.Error("reply or quoted material changed in transit")
	}
}

func TestMentionReplyQuote(t *testing.T) {
	for _, result := range []chatResult{
		plainChat("<blockquote>не цитата</blockquote>"),
		{"Ответ 💡", "if True:\n    print('😀 <&>')"},
		{"Python: ошибка", strings.Repeat("    print('a')\n", 600)},
		{strings.Repeat("🧩", 3000), "print('" + strings.Repeat("✅😀", 3000) + "')"},
	} {
		checkChatDelivery(t, result, result.quote)
	}
}
