package openiris

import (
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mymmrac/telego"
)

func irisMessageURL(chat telego.Chat, messageID int) string {
	if chat.Username != "" {
		return fmt.Sprintf("https://t.me/%s/%d", chat.Username, messageID)
	}
	id := strconv.FormatInt(chat.ID, 10)
	if strings.HasPrefix(id, "-100") {
		return fmt.Sprintf("https://t.me/c/%s/%d", strings.TrimPrefix(id, "-100"), messageID)
	}
	return ""
}

func irisBookmarkLink(chat telego.Chat, messageID int, title string) string {
	label := html.EscapeString(title)
	if link := irisMessageURL(chat, messageID); link != "" {
		return `<a href="` + html.EscapeString(link) + `">` + label + `</a>`
	}
	return label + fmt.Sprintf(" (сообщение %d; для ссылок нужна супергруппа)", messageID)
}

func handleIrisBookmarks(bot *telego.Bot, msg *telego.Message, text, key string) error {
	line, _, _ := strings.Cut(text, "\n")
	low := strings.ToLower(line)
	parts := strings.Fields(line)
	if key == "bookmark_add" {
		title := strings.TrimSpace(line[len("+закладка"):])
		if title == "" || utf8.RuneCountInString(title) > 200 {
			return errors.New("укажите название закладки длиной до 200 символов")
		}
		messageID := msg.MessageID
		if msg.ReplyToMessage != nil {
			messageID = msg.ReplyToMessage.MessageID
		}
		result, err := db.Exec(`INSERT INTO iris_bookmarks(chat_id, user_id, message_id, title, hidden)
			VALUES (?, ?, ?, ?, EXISTS(SELECT 1 FROM iris_bookmark_blocks WHERE chat_id = ? AND user_id = ?))`,
			msg.Chat.ID, msg.From.ID, messageID, title, msg.Chat.ID, msg.From.ID)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("🔖 | Закладка №%d сохранена.", id))
		return nil
	}
	if key == "bookmark_view" || irisStarts(low, "-закладка", "исключить закладку") {
		index := 1
		if irisStarts(low, "исключить закладку") {
			index = 2
		}
		if len(parts) <= index {
			return errors.New("укажите номер закладки")
		}
		id, err := strconv.ParseInt(parts[index], 10, 64)
		if err != nil {
			return errors.New("некорректный номер закладки")
		}
		var ownerID int64
		var messageID int
		var title string
		if err := db.QueryRow(`SELECT user_id, message_id, title FROM iris_bookmarks WHERE chat_id = ? AND id = ?`, msg.Chat.ID, id).Scan(&ownerID, &messageID, &title); err != nil {
			return errors.New("закладка не найдена")
		}
		if key == "bookmark_view" {
			sendMsg(bot, msg.Chat.ID, "🔖 "+irisBookmarkLink(msg.Chat, messageID, title))
			return nil
		}
		if ownerID != msg.From.ID && !canUseCommand(bot, msg, "bookmark_moderate") {
			return nil
		}
		if strings.HasPrefix(low, "-закладка") {
			err = irisRequireAffected(db.Exec(`DELETE FROM iris_bookmarks WHERE chat_id = ? AND id = ?`, msg.Chat.ID, id))
		} else {
			err = irisRequireAffected(db.Exec(`UPDATE iris_bookmarks SET hidden = 1 WHERE chat_id = ? AND id = ?`, msg.Chat.ID, id))
		}
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ | Готово.")
		}
		return err
	}
	if key == "bookmark_moderate" {
		target := resolveTarget(bot, msg, parts)
		if target <= 0 {
			return errors.New("укажите пользователя ответом, ID или @username")
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		hidden := strings.HasPrefix(low, "-кладмен")
		if hidden {
			_, err = tx.Exec(`INSERT OR IGNORE INTO iris_bookmark_blocks(chat_id, user_id) VALUES (?, ?)`, msg.Chat.ID, target)
		} else {
			_, err = tx.Exec(`DELETE FROM iris_bookmark_blocks WHERE chat_id = ? AND user_id = ?`, msg.Chat.ID, target)
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE iris_bookmarks SET hidden = ? WHERE chat_id = ? AND user_id = ?`, hidden, msg.Chat.ID, target); err != nil {
			return err
		}
		if err = tx.Commit(); err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ | Видимость закладок пользователя изменена.")
		}
		return err
	}
	where := "chat_id = ? AND hidden = 0"
	args := []any{msg.Chat.ID}
	page := 1
	if irisStarts(low, "мои закладки") {
		where = "chat_id = ? AND user_id = ?"
		args = append(args, msg.From.ID)
		page = parsePage(parts, 2)
	} else if irisStarts(low, "закладки") {
		target := resolveTarget(bot, msg, parts)
		if target <= 0 {
			return errors.New("укажите автора закладок")
		}
		where = "chat_id = ? AND user_id = ?"
		args = append(args, target)
		page = parsePage(parts, 2)
	} else {
		page = parsePage(parts, 1)
	}
	var total int
	if err := db.QueryRow(`SELECT COUNT(*) FROM iris_bookmarks WHERE `+where, args...).Scan(&total); err != nil {
		return err
	}
	if total == 0 {
		sendMsgPlain(bot, msg.Chat.ID, "🔖 | Закладок нет.")
		return nil
	}
	page, pages, offset := getPageBounds(total, page, 10)
	rows, err := db.Query(`SELECT id, message_id, title FROM iris_bookmarks WHERE `+where+` ORDER BY id DESC LIMIT 10 OFFSET ?`, append(args, offset)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := "🔖 <b>Закладки</b>\n"
	for rows.Next() {
		var id int64
		var messageID int
		var title string
		if err := rows.Scan(&id, &messageID, &title); err != nil {
			return err
		}
		out += fmt.Sprintf("\n%d. %s", id, irisBookmarkLink(msg.Chat, messageID, title))
	}
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("%s\n\nСтраница %d/%d", out, page, pages))
	return rows.Err()
}
