package openiris

import (
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

func recordIrisRank(chatID, userID, adminID int64, oldRank, newRank int) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE users SET rank = ? WHERE chat_id = ? AND user_id = ? AND rank = ?`, newRank, chatID, userID, oldRank)
	if err := irisRequireAffected(result, err); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO iris_role_log(chat_id, user_id, admin_id, old_rank, new_rank, created_at) VALUES (?, ?, ?, ?, ?, ?)`, chatID, userID, adminID, oldRank, newRank, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func handleIrisRoles(bot *telego.Bot, msg *telego.Message, text, key string) error {
	parts := strings.Fields(text)
	low := strings.ToLower(text)
	if key == "roles_log" {
		where := "chat_id = ?"
		args := []any{msg.Chat.ID}
		targetID := int64(0)
		if irisStarts(low, "мой модер лог") {
			targetID = msg.From.ID
		} else if irisStarts(low, "твой модер лог", "кто назначил", "роль") {
			start := 3
			if irisStarts(low, "кто назначил") {
				start = 2
			} else if irisStarts(low, "роль") {
				start = 1
			}
			targetID = resolveTarget(bot, msg, append([]string{"target"}, parts[start:]...))
			if targetID <= 0 {
				return errors.New("укажите пользователя")
			}
		} else if irisStarts(low, "модер лог от") {
			adminID := resolveTarget(bot, msg, append([]string{"target"}, parts[3:]...))
			if adminID <= 0 {
				return errors.New("укажите модератора")
			}
			where += " AND admin_id = ?"
			args = append(args, adminID)
		}
		if targetID > 0 {
			where += " AND user_id = ?"
			args = append(args, targetID)
		}
		rows, err := db.Query(`SELECT user_id, admin_id, old_rank, new_rank, created_at FROM iris_role_log WHERE `+where+` ORDER BY id DESC LIMIT 20`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "🎖 <b>Изменения рангов</b>\n"
		for rows.Next() {
			var userID, adminID, timestamp int64
			var oldRank, newRank int
			if err := rows.Scan(&userID, &adminID, &oldRank, &newRank, &timestamp); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%s: %s — %d → %d, модератор %s", time.Unix(timestamp, 0).Format("02.01 15:04"), getMention(userID, strconv.FormatInt(userID, 10)), oldRank, newRank, getMention(adminID, strconv.FormatInt(adminID, 10)))
		}
		sendMsg(bot, msg.Chat.ID, out)
		return rows.Err()
	}
	if low == "восстановить создателя" {
		member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(msg.Chat.ID), UserID: msg.From.ID})
		if err != nil || member.MemberStatus() != telego.MemberStatusCreator {
			return errors.New("восстановить права может только текущий создатель чата в Telegram")
		}
		ensureUserRecord(msg.From.ID, msg.Chat.ID, msg.From.Username, msg.From.FirstName)
		var old int
		if err := db.QueryRow(`SELECT rank FROM users WHERE chat_id = ? AND user_id = ?`, msg.Chat.ID, msg.From.ID).Scan(&old); err != nil {
			return err
		}
		if err := recordIrisRank(msg.Chat.ID, msg.From.ID, msg.From.ID, old, 5); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "👑 | Права создателя восстановлены.")
		return nil
	}
	if len(parts) < 2 && (msg.ReplyToMessage == nil || msg.ReplyToMessage.From == nil) {
		return errors.New("укажите пользователя и при необходимости ранг 1–5")
	}
	args := parts[1:]
	desired, explicit := 1, false
	if len(args) > 0 && !strings.EqualFold(parts[0], "снять") {
		if n, err := strconv.Atoi(args[0]); err == nil && n >= 1 && n <= 5 {
			desired, explicit = n, true
			args = args[1:]
		}
	}
	targetID := resolveTarget(bot, msg, append([]string{"target"}, args...))
	if targetID <= 0 || targetID == msg.From.ID {
		return errors.New("укажите другого известного пользователя")
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(msg.Chat.ID), UserID: targetID})
	if err != nil {
		return errors.New("не удалось проверить участника в Telegram; ранг не изменён")
	}
	if member.MemberStatus() == telego.MemberStatusCreator {
		return errors.New("ранг создателя Telegram изменять нельзя")
	}
	ensureUserRecord(targetID, msg.Chat.ID, member.MemberUser().Username, member.MemberUser().FirstName)
	old := getUserRank(targetID, msg.Chat.ID, bot)
	actorRank := getUserRank(msg.From.ID, msg.Chat.ID, bot)
	if strings.EqualFold(parts[0], "снять") {
		desired = 0
	} else if !explicit && !strings.EqualFold(parts[0], "+модер") {
		switch strings.ToLower(parts[0]) {
		case "повысить":
			desired = old + 1
		case "понизить":
			desired = old - 1
		}
	}
	if desired < 0 || desired > 5 {
		return errors.New("допустимые ранги: 0–5")
	}
	if actorRank < 1 || (actorRank < 5 && (old >= actorRank || desired >= actorRank)) {
		return errors.New("нельзя менять равный/старший ранг или назначать ранг не ниже своего")
	}
	if err := recordIrisRank(msg.Chat.ID, targetID, msg.From.ID, old, desired); err != nil {
		return err
	}
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("🎖 | %s: %s → %s", getMention(targetID, member.MemberUser().FirstName), html.EscapeString(irisRankTitle(msg.Chat.ID, old)), html.EscapeString(irisRankTitle(msg.Chat.ID, desired))))
	return nil
}
