package openiris

import (
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// Only the dispatcher supplies a quote, never the model's final answer.
type chatResult struct {
	text, quote string
	notice      bool
}

func plainChat(text string) chatResult { return chatResult{text: text} }

func chatNotice(text string) chatResult { return chatResult{text: text, notice: true} }

// A Telegram bot also authors bridge messages and commands. Only successful
// conversation sends grant reply routing, never their text or author alone.
type chatReplyID struct {
	chat      int64
	topic, id int
	expires   time.Time
}

type chatReplies struct {
	mu      sync.Mutex
	entries [1024]chatReplyID
	next    int
}

func (r *chatReplies) remember(msg *telego.Message, id int, now time.Time) {
	if id <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[r.next] = chatReplyID{msg.Chat.ID, topicID(msg), id, now.Add(24 * time.Hour)}
	r.next = (r.next + 1) % len(r.entries)
}

func (r *chatReplies) matches(msg *telego.Message, now time.Time) bool {
	p := msg.ReplyToMessage
	if meUser == nil || meUser.ID == 0 || p == nil || p.From == nil || p.From.ID != meUser.ID || p.MessageID <= 0 {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.entries {
		if e.id == p.MessageID && e.chat == msg.Chat.ID && e.topic == topicID(msg) && now.Before(e.expires) {
			return true
		}
	}
	return false
}

// Leave whitespace untouched: it can be significant in a Python script.
func chatChunk(s string) (string, string) {
	units, line := 0, 0
	for i, r := range s {
		units += utf16.RuneLen(r)
		if units > 4096 {
			if line > 0 && strings.TrimSpace(s[:line]) != "" {
				i = line
			}
			return s[:i], s[i:]
		}
		if r == '\n' {
			line = i + 1
		}
	}
	return s, ""
}

func (a chatResult) send(bot *telego.Bot, msg *telego.Message, replies *chatReplies) {
	p := &telego.SendMessageParams{
		ChatID:             tu.ID(msg.Chat.ID),
		ReplyParameters:    &telego.ReplyParameters{ChatID: tu.ID(msg.Chat.ID), MessageID: msg.MessageID},
		LinkPreviewOptions: &telego.LinkPreviewOptions{IsDisabled: true},
	}
	if msg.IsTopicMessage {
		p.MessageThreadID = msg.MessageThreadID
	}
	for a.text != "" || a.quote != "" {
		p.Entities = nil
		p.Text, a.text = chatChunk(a.text)
		// Keep the entire quote together when possible, on a new message
		// if necessary. Offsets restart at zero for each continuation.
		if a.quote != "" && (p.Text == "" || (a.text == "" && utf16Len(p.Text)+2+utf16Len(a.quote) <= 4096)) {
			if p.Text != "" {
				p.Text += "\n\n"
			}
			var part string
			part, a.quote = chatChunk(a.quote)
			p.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBlockquote, Offset: utf16Len(p.Text), Length: utf16Len(part)}}
			p.Text += part
		}
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		sent, err := bot.SendMessage(p)
		if err != nil || sent == nil {
			log.Print("AI: Telegram reply failed")
			return
		}
		if !a.notice && replies != nil {
			replies.remember(msg, sent.MessageID, time.Now())
		}
	}
}
