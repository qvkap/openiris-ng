package openiris

import (
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

func handleIrisReports(bot *telego.Bot, msg *telego.Message, text, key string) error {
	line, reason, _ := strings.Cut(text, "\n")
	if key == "report" {
		if msg.ReplyToMessage == nil || msg.ReplyToMessage.From == nil {
			return errors.New("отправьте !репорт ответом на сообщение нарушителя; причину укажите с новой строки")
		}
		target := msg.ReplyToMessage.From
		if target.ID == msg.From.ID || target.IsBot {
			return errors.New("нельзя жаловаться на себя или бота")
		}
		reason = strings.TrimSpace(reason)
		if reason == "" {
			reason = "Без причины"
		}
		if utf16Len(reason) > 1000 {
			return errors.New("причина не должна превышать 1000 символов")
		}
		result, err := db.Exec(`INSERT OR IGNORE INTO iris_reports(chat_id, reporter_id, target_id, message_id, reason, created_at) VALUES (?, ?, ?, ?, ?, ?)`, msg.Chat.ID, msg.From.ID, target.ID, msg.ReplyToMessage.MessageID, reason, time.Now().Unix())
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return errors.New("вы уже отправили жалобу на это сообщение")
		}
		id, _ := result.LastInsertId()
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("🚩 <b>Репорт №%d</b>\nНа: %s\nОт: %s\n%s\n\n%s", id, getMention(target.ID, target.FirstName), getMention(msg.From.ID, msg.From.FirstName), irisBookmarkLink(msg.Chat, msg.ReplyToMessage.MessageID, "Сообщение"), html.EscapeString(reason)))
		return nil
	}
	low := strings.ToLower(line)
	if low == "сброс репортов" {
		_, err := db.Exec(`UPDATE iris_reports SET status = 'closed' WHERE chat_id = ? AND status = 'open'`, msg.Chat.ID)
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ | Все открытые репорты закрыты.")
		}
		return err
	}
	if irisStarts(low, "закрыть репорт") {
		parts := strings.Fields(line)
		if len(parts) != 3 {
			return errors.New("формат: закрыть репорт {номер}")
		}
		id, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return errors.New("некорректный номер репорта")
		}
		if err := irisRequireAffected(db.Exec(`UPDATE iris_reports SET status = 'closed' WHERE chat_id = ? AND id = ? AND status = 'open'`, msg.Chat.ID, id)); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ | Репорт закрыт.")
		return nil
	}
	page := parsePageArg(line)
	var total int
	if err := db.QueryRow(`SELECT COUNT(*) FROM iris_reports WHERE chat_id = ? AND status = 'open'`, msg.Chat.ID).Scan(&total); err != nil {
		return err
	}
	if total == 0 {
		sendMsgPlain(bot, msg.Chat.ID, "🚩 | Открытых репортов нет.")
		return nil
	}
	page, pages, offset := getPageBounds(total, page, 10)
	rows, err := db.Query(`SELECT id, target_id, message_id, reason FROM iris_reports WHERE chat_id = ? AND status = 'open' ORDER BY id DESC LIMIT 10 OFFSET ?`, msg.Chat.ID, offset)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := "🚩 <b>Открытые репорты</b>\n"
	for rows.Next() {
		var id, target int64
		var messageID int
		var reason string
		if err := rows.Scan(&id, &target, &messageID, &reason); err != nil {
			return err
		}
		out += fmt.Sprintf("\n№%d: %s (ID %d)\n%s\n", id, irisBookmarkLink(msg.Chat, messageID, "Сообщение"), target, html.EscapeString(safeSubstring(reason, 150)))
	}
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("%s\nСтраница %d/%d\nЗакрыть: закрыть репорт {номер}", out, page, pages))
	return rows.Err()
}
