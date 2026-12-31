package openiris

import (
	"bytes"
	"net/url"
	"regexp"
	"strings"

	"github.com/mymmrac/telego"
)

const privateChatNotice = "Секреты не выдаю и не пересылаю. Убери их из запроса."

var (
	credentialPattern = regexp.MustCompile(`(?i)[0-9]{5,}:[a-z0-9_-]{30,}|\b[a-f0-9]{48}\b|\b(?:gh[pousr]_|github_pat_|sk-)[a-z0-9_-]{16,}|(?:token|password|пароль|токен|api[ _-]?key)\s*[:=]\s*\S+|bearer\s+\S+|(?:привязать|код привязки|активировать чек|чек)\s+\S+|^\s*\d{6}\s*$`)
	secretRequest     = regexp.MustCompile(`(?i)токен|парол|секретн\S* ключ|ключ доступа|конфиг бота|cfg\.kdl|\.env\b|\b(?:bot[_ -]?token|token|password|api[ _-]?key|credentials)\b`)
)

func configuredSecrets() []string {
	appCfgMu.RLock()
	defer appCfgMu.RUnlock()
	return []string{botToken, appCfg.Bot.Token, appCfg.XMPP.Password, appCfg.XMPP.MUCPassword}
}

// Compare locally. Never put the configured values into a model prompt,
// a search query, an error message or a log line.
func containsCredential(fields ...string) bool {
	secrets := configuredSecrets()
	for _, field := range fields {
		if field == "" {
			continue
		}
		if decoded, err := url.PathUnescape(field); err == nil && decoded != field {
			field += "\n" + decoded
		}
		if credentialPattern.MatchString(field) {
			return true
		}
		for _, secret := range secrets {
			if secret != "" && strings.Contains(field, secret) {
				return true
			}
		}
	}
	return false
}

func sensitiveFile(data []byte) bool {
	for _, secret := range configuredSecrets() {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			return true
		}
	}
	// Do not run a Unicode regexp over large binary media.
	return !bytes.Contains(data, []byte{0}) && credentialPattern.Match(data)
}

func telegramSensitive(msg *telego.Message) bool {
	for _, m := range []*telego.Message{msg, msg.ReplyToMessage} {
		if m == nil {
			continue
		}
		_, name, mime := extractTGFileMeta(m)
		if containsCredential(m.Text, m.Caption, name, mime) {
			return true
		}
		if m.Quote != nil && containsCredential(m.Quote.Text) {
			return true
		}
		if m.ForumTopicCreated != nil && containsCredential(m.ForumTopicCreated.Name) {
			return true
		}
		for _, entities := range [][]telego.MessageEntity{m.Entities, m.CaptionEntities} {
			for _, e := range entities {
				if e.URL != "" && containsCredential(e.URL) {
					return true
				}
			}
		}
	}
	return false
}
