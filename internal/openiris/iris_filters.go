package openiris

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/mymmrac/telego"
)

var irisBotUsername = regexp.MustCompile(`^[a-z0-9_]{5,32}$`)
var irisFilterLink = regexp.MustCompile(`(?i)(?:https?://|tg://|(?:t\.me|telegram\.me)/)[^\s<>]+`)
var irisProfanity = regexp.MustCompile(`(?i)(?:^|[^\p{L}])(?:бля(?:д[ььи]|ть|ха)?|сука|суки|хуй[\p{L}]*|пизд[\p{L}]*|еб(?:ать|ан[\p{L}]*|нул[\p{L}]*))(?:$|[^\p{L}])`)

func normalizeIrisFilterURL(input string) string {
	input = strings.TrimSpace(input)
	if input != "" && !strings.Contains(input, "://") && !strings.HasPrefix(input, "//") {
		input = "https://" + input
	}
	u, err := url.Parse(input)
	if err != nil || u.Hostname() == "" || strings.ContainsAny(input, "\r\n\t ") {
		return ""
	}
	if u.Scheme == "tg" {
		switch u.Host {
		case "join":
			return normalizeIrisFilterURL("https://t.me/+" + u.Query().Get("invite"))
		case "resolve":
			return normalizeIrisFilterURL("https://t.me/" + u.Query().Get("domain"))
		case "user":
			if u.Query().Get("id") != "" {
				return u.String()
			}
		}
		return ""
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	if u.Host == "telegram.me" || u.Host == "www.t.me" {
		u.Host = "t.me"
	}
	if u.Path == "" {
		u.Path = "/"
	}
	// Fragments do not change the destination sent to a server.
	u.Fragment = ""
	return u.String()
}

func irisEntityText(text string, entity telego.MessageEntity) string {
	units := utf16.Encode([]rune(text))
	if entity.Offset < 0 || entity.Length <= 0 || entity.Offset > len(units) || entity.Length > len(units)-entity.Offset {
		return ""
	}
	return string(utf16.Decode(units[entity.Offset : entity.Offset+entity.Length]))
}

func irisMessageURLs(msg *telego.Message) []string {
	text, entities := msg.Text, msg.Entities
	if text == "" {
		text, entities = msg.Caption, msg.CaptionEntities
	}
	var links []string
	for _, entity := range entities {
		switch entity.Type {
		case telego.EntityTypeTextLink:
			links = append(links, entity.URL)
		case telego.EntityTypeURL:
			links = append(links, irisEntityText(text, entity))
		case telego.EntityTypeMention:
			links = append(links, "https://t.me/"+strings.TrimPrefix(irisEntityText(text, entity), "@"))
		case telego.EntityTypeTextMention:
			if entity.User != nil {
				links = append(links, fmt.Sprintf("tg://user?id=%d", entity.User.ID))
			}
		}
	}
	for _, match := range irisFilterLink.FindAllString(text, -1) {
		links = append(links, strings.TrimRight(match, ".,!?;:)]}\"'"))
	}
	seen := map[string]bool{}
	var result []string
	for _, link := range links {
		normalized := normalizeIrisFilterURL(link)
		if normalized != "" && !seen[normalized] {
			seen[normalized] = true
			result = append(result, normalized)
		}
	}
	return result
}

func irisURLFilterKind(input string) string {
	u, err := url.Parse(input)
	if err != nil {
		return ""
	}
	if u.Scheme == "tg" {
		return "теги"
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == "t.me" || host == "telegram.me" {
		if strings.HasPrefix(u.Path, "/+") || strings.HasPrefix(u.Path, "/joinchat/") {
			return "чаты"
		}
		return "теги"
	}
	return "сайты"
}

func loadIrisMessageFilters(chatID int64) (map[string]irisFilter, error) {
	rows, err := db.Query(`SELECT event,param1,param2,admin_id FROM iris_filters WHERE chat_id=? AND enabled=1`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	filters := map[string]irisFilter{}
	for rows.Next() {
		var filter irisFilter
		if err := rows.Scan(&filter.Event, &filter.Param1, &filter.Param2, &filter.AdminID); err != nil {
			return nil, err
		}
		filters[filter.Event] = filter
	}
	return filters, rows.Err()
}

func irisFilterAllowed(chatID int64, kind, value string) (bool, error) {
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM iris_filter_allowlist WHERE chat_id=? AND kind=? AND value=?`, chatID, kind, value).Scan(&count)
	return count > 0, err
}

func recordIrisFilterMessage(msg *telego.Message, now time.Time) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	sticker := msg.Sticker != nil || msg.Animation != nil
	if _, err := tx.Exec(`INSERT OR IGNORE INTO iris_filter_messages VALUES (?,?,?,?,?)`, msg.Chat.ID, msg.From.ID, msg.MessageID, now.Unix(), sticker); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM iris_filter_messages WHERE sent_at<?`, now.Add(-time.Hour).Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func detectIrisFilterEvent(msg *telego.Message, filters map[string]irisFilter, now time.Time) (string, int64, error) {
	if msg.From == nil {
		return "", 0, errors.New("неизвестный автор сообщения")
	}
	if _, slow := filters["мр"]; slow {
		if err := recordIrisFilterMessage(msg, now); err != nil {
			return "", 0, err
		}
	} else if _, stickers := filters["стикеры"]; stickers {
		if err := recordIrisFilterMessage(msg, now); err != nil {
			return "", 0, err
		}
	}
	if filter, ok := filters["гс"]; ok && (msg.Voice != nil || msg.VideoNote != nil) {
		return "гс", filter.AdminID, nil
	}
	if filter, ok := filters["гостевые боты"]; ok && msg.ViaBot != nil {
		allowed, err := irisFilterAllowed(msg.Chat.ID, "bot", strings.ToLower(msg.ViaBot.Username))
		if err != nil {
			return "", 0, err
		}
		if !allowed {
			return "гостевые боты", filter.AdminID, nil
		}
	}
	for _, link := range irisMessageURLs(msg) {
		kind := irisURLFilterKind(link)
		filter, ok := filters[kind]
		if !ok {
			continue
		}
		allowed, err := irisFilterAllowed(msg.Chat.ID, "url", link)
		if err != nil {
			return "", 0, err
		}
		if !allowed {
			return kind, filter.AdminID, nil
		}
	}
	text := msg.Text
	if text == "" {
		text = msg.Caption
	}
	if filter, ok := filters["маты"]; ok && irisProfanity.MatchString(strings.ReplaceAll(strings.ToLower(text), "ё", "е")) {
		return "маты", filter.AdminID, nil
	}
	if filter, ok := filters["капс"]; ok {
		letters, upper := 0, 0
		for _, r := range text {
			if unicode.IsLetter(r) {
				letters++
				if unicode.IsUpper(r) {
					upper++
				}
			}
		}
		if letters >= filter.Param2 && letters > 0 && upper*100 >= letters*filter.Param1 {
			return "капс", filter.AdminID, nil
		}
	}
	if filter, ok := filters["стикеры"]; ok && (msg.Sticker != nil || msg.Animation != nil) {
		rows, err := db.Query(`SELECT sticker FROM iris_filter_messages WHERE chat_id=? AND user_id=? AND message_id<=? ORDER BY message_id DESC LIMIT 100`, msg.Chat.ID, msg.From.ID, msg.MessageID)
		if err != nil {
			return "", 0, err
		}
		count := 0
		for rows.Next() {
			var sticker bool
			if err := rows.Scan(&sticker); err != nil {
				rows.Close()
				return "", 0, err
			}
			if !sticker {
				break
			}
			count++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", 0, err
		}
		if count >= max(1, filter.Param1) {
			return "стикеры", filter.AdminID, nil
		}
	}
	if filter, ok := filters["мр"]; ok {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM iris_filter_messages WHERE chat_id=? AND user_id=? AND sent_at>? AND message_id<=?`, msg.Chat.ID, msg.From.ID, now.Add(-time.Duration(filter.Param2)*time.Second).Unix(), msg.MessageID).Scan(&count); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", 0, err
		}
		if count > filter.Param1 {
			return "мр", filter.AdminID, nil
		}
	}
	return "", 0, nil
}
