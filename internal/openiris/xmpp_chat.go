package openiris

import (
	"fmt"
	"io"
	"strings"
)

func xmppAddress(body, nick string) (string, bool) {
	body = strings.TrimSpace(body)
	for _, name := range []string{nick, "Ирис"} {
		if name == "" {
			continue
		}
		if prompt, ok := mentionPrompt(body, name); ok {
			return prompt, true
		}
		if len(body) < len(name) || !strings.EqualFold(body[:len(name)], name) {
			continue
		}
		rest := body[len(name):]
		if rest == "" || rest[0] == ':' || rest[0] == ',' {
			return strings.TrimSpace(strings.TrimLeft(rest, ",:")), true
		}
	}
	return "", false
}

func xmppChatText(nick string, a chatResult) string {
	text := nick + ": " + a.text
	if a.quote != "" {
		text += "\n> " + strings.ReplaceAll(a.quote, "\n", "\n> ")
	}
	return text
}

// Capture the connection that received the question. A late answer must
// never be sent on a replacement connection, even if the room is the same.
func (c *mentionChat) startXMPP(client *xmppClient, msg xmppIncoming, prompt string) {
	ctx := msg.Session
	if ctx == nil || ctx.Err() != nil || prompt == "" || strings.HasPrefix(prompt, ">") || chatCommand(prompt, "") || containsCredential(msg.Nick) {
		return
	}
	client.mu.Lock()
	conn := client.conn
	client.mu.Unlock()
	if conn == nil {
		return
	}
	select {
	case c.xmppJobs <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-c.xmppJobs }()
		key := xmppUserKey(msg.BareJID, msg.Nick)
		identified := strings.TrimSpace(msg.BareJID) != ""
		id := xmppSyntheticUserID(key)
		if identified {
			id = xmppEffectiveUserID(key)
		}
		chatID := configuredChatID()
		allowed := func() bool {
			return ctx.Err() == nil && (!identified || xmppEffectiveUserID(key) == id) && xmppChatAllowed(chatID, id, identified)
		}
		if !allowed() {
			return
		}
		send := func(a chatResult) {
			if ctx.Err() != nil {
				return
			}
			text := xmppChatText(msg.Nick, a)
			if containsCredential(text) {
				return
			}
			_, _ = io.WriteString(conn, fmt.Sprintf("<message type='groupchat' to='%s'><body>%s</body></message>", xmlEsc(client.room), xmlEsc(text)))
		}
		if containsCredential(msg.Body, msg.OOBURL, prompt) || secretRequest.MatchString(prompt) {
			send(chatNotice(privateChatNotice))
			return
		}
		job := textChatJob(prompt)
		if strings.Contains(prompt, "\n>") {
			job = chatJob{kind: "plain", text: prompt}
		}
		c.respond(ctx, id, nil, nil, job, allowed, send)
	}()
}
