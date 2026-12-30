package openiris

import (
	"log"
	"strings"
	"unicode/utf16"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

// Only the dispatcher supplies a quote, never the model's final answer.
type chatResult struct {
	text, quote string
}

func plainChat(text string) chatResult { return chatResult{text: text} }

func sendChatReply(bot *telego.Bot, msg *telego.Message, text string) {
	plainChat(text).send(bot, msg)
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

func (a chatResult) send(bot *telego.Bot, msg *telego.Message) {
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
		if _, err := bot.SendMessage(p); err != nil {
			log.Print("AI: Telegram reply failed")
			return
		}
	}
}
