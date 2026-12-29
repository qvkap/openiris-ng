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

func getIrisDefaultDuration(chatID int64, setting string, fallback time.Duration) time.Duration {
	var value string
	if err := db.QueryRow(`SELECT value FROM iris_defaults WHERE chat_id = ? AND setting = ?`, chatID, setting).Scan(&value); err == nil {
		if value == "навсегда" {
			return 0
		}
		if duration := parseTime(value); duration > 0 {
			return duration
		}
	}
	return fallback
}

func handleIrisModerationDefaults(bot *telego.Bot, msg *telego.Message, text string) error {
	parts := strings.Fields(text)
	if len(parts) < 3 {
		return errors.New("укажите значение настройки")
	}
	value := strings.Join(parts[2:], " ")
	if strings.EqualFold(parts[0], "варны") {
		if strings.EqualFold(parts[1], "лимит") {
			limit, err := strconv.Atoi(value)
			if err != nil || limit < 1 || limit > 1000 {
				return errors.New("лимит варнов: 1–1000")
			}
			if err := updateConfig(func(cfg *appConfig) { cfg.Chat.WarnLimit = limit }); err != nil {
				return err
			}
		} else {
			if parseTime(value) < time.Minute {
				return errors.New("нужен период от 1 минуты")
			}
			if err := updateConfig(func(cfg *appConfig) {
				if strings.EqualFold(parts[1], "чс") {
					cfg.Chat.WarnAction, cfg.Chat.WarnActionTime = moderationActionBan, value
				} else {
					cfg.Chat.WarnDefaultTime = value
				}
			}); err != nil {
				return err
			}
		}
	} else {
		setting := "mute"
		if strings.EqualFold(parts[0], "бан") {
			setting = "ban"
		}
		if !(setting == "ban" && strings.EqualFold(value, "навсегда")) && parseTime(value) < time.Minute {
			return errors.New("нужен период от 1 минуты; для бана допустимо «навсегда»")
		}
		if _, err := db.Exec(`INSERT INTO iris_defaults(chat_id, setting, value) VALUES (?, ?, ?) ON CONFLICT(chat_id, setting) DO UPDATE SET value = excluded.value`, msg.Chat.ID, setting, strings.ToLower(value)); err != nil {
			return err
		}
	}
	sendMsgPlain(bot, msg.Chat.ID, "✅ | Настройка сохранена.")
	return nil
}

func canOverrideIrisPunishment(bot *telego.Bot, msg *telego.Message, target *targetUser, actionType string) bool {
	cleanupExpiredModerationActions()
	actions, err := findMatchingModerationActions(msg.Chat.ID, target, []string{moderationStatusActive, moderationStatusPending}, actionType)
	if err != nil {
		sendMsgPlain(bot, msg.Chat.ID, "❌ | Не удалось проверить автора наказания.")
		return false
	}
	actorRank := getUserRank(msg.From.ID, msg.Chat.ID, bot)
	for _, action := range actions {
		if action.AdminID != msg.From.ID && getUserRank(action.AdminID, msg.Chat.ID, bot) > actorRank {
			sendMsgPlain(bot, msg.Chat.ID, "❌ | Нельзя изменять наказание вышестоящего модератора.")
			return false
		}
	}
	return true
}

func canOverrideIrisWarns(bot *telego.Bot, msg *telego.Message, targetID int64) bool {
	rows, err := db.Query(`SELECT DISTINCT admin_id FROM warns WHERE chat_id = ? AND user_id = ?`, msg.Chat.ID, targetID)
	if err != nil {
		return false
	}
	var authors []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false
		}
		authors = append(authors, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false
	}
	actorRank := getUserRank(msg.From.ID, msg.Chat.ID, bot)
	for _, id := range authors {
		if id != msg.From.ID && getUserRank(id, msg.Chat.ID, bot) > actorRank {
			sendMsgPlain(bot, msg.Chat.ID, "❌ | Нельзя снимать варны вышестоящего модератора.")
			return false
		}
	}
	return true
}

func removeIrisWarns(bot *telego.Bot, msg *telego.Message, parts []string) error {
	args := sliceOrEmpty(parts, 2) // снять варн / снять варны
	count, warnID := 1, int64(0)
	if len(args) >= 2 && strings.EqualFold(args[0], "номер") {
		var err error
		warnID, err = strconv.ParseInt(args[1], 10, 64)
		if err != nil || warnID <= 0 {
			return errors.New("некорректный номер варна")
		}
		args = args[2:]
	} else if len(args) > 0 && strings.EqualFold(parts[1], "варны") {
		var err error
		count, err = strconv.Atoi(args[0])
		if err != nil || count < 1 || count > 1000 {
			return errors.New("количество варнов: 1–1000")
		}
		args = args[1:]
	}
	targetID := resolveTarget(bot, msg, append([]string{"target"}, args...))
	if targetID <= 0 {
		return errors.New("укажите пользователя")
	}
	if !canOverrideIrisWarns(bot, msg, targetID) {
		return nil
	}
	var err error
	if warnID > 0 {
		err = irisRequireAffected(db.Exec(`DELETE FROM warns WHERE chat_id = ? AND user_id = ? AND id = ?`, msg.Chat.ID, targetID, warnID))
	} else {
		err = irisRequireAffected(db.Exec(`DELETE FROM warns WHERE id IN (SELECT id FROM warns WHERE chat_id = ? AND user_id = ? ORDER BY id DESC LIMIT ?)`, msg.Chat.ID, targetID, count))
	}
	if err == nil {
		sendMsgPlain(bot, msg.Chat.ID, "✅ | Предупреждения сняты.")
	}
	return err
}

func handleIrisPunishmentInfo(bot *telego.Bot, msg *telego.Message, text, key string) error {
	parts := strings.Fields(text)
	targetID := msg.From.ID
	args := parts[1:]
	if irisStarts(strings.ToLower(text), "проверить мут") {
		args = parts[2:]
	}
	if !strings.EqualFold(text, "мои варны") {
		targetID = resolveTarget(bot, msg, append([]string{"target"}, args...))
		if targetID <= 0 {
			return errors.New("укажите пользователя")
		}
	}
	if key == "warns_view" {
		rows, err := db.Query(`SELECT id, reason, expires_at FROM warns WHERE chat_id = ? AND user_id = ? AND expires_at > ? ORDER BY id DESC LIMIT 10`, msg.Chat.ID, targetID, time.Now().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "⚠️ <b>Действующие предупреждения</b>\n"
		found := false
		for rows.Next() {
			var id int64
			var reason, until string
			if err := rows.Scan(&id, &reason, &until); err != nil {
				return err
			}
			found = true
			out += fmt.Sprintf("\n№%d: %s\nДо: %s\n", id, html.EscapeString(safeSubstring(reason, 180)), html.EscapeString(until))
		}
		if !found {
			out += "\nПредупреждений нет."
		}
		sendMsg(bot, msg.Chat.ID, out)
		return rows.Err()
	}
	actionType := moderationActionBan
	if strings.HasPrefix(strings.ToLower(text), "проверить мут") {
		actionType = moderationActionMute
	}
	cleanupExpiredModerationActions()
	actions, err := findMatchingModerationActions(msg.Chat.ID, &targetUser{id: targetID}, []string{moderationStatusActive, moderationStatusPending}, actionType)
	if err != nil {
		return err
	}
	if len(actions) == 0 {
		sendMsgPlain(bot, msg.Chat.ID, "ℹ️ | В базе OpenIris нет действующего наказания.")
		return nil
	}
	action := actions[0]
	sendMsg(bot, msg.Chat.ID, fmt.Sprintf("📜 %s\nМодератор: %s\nСрок: %s", html.EscapeString(action.Reason), getMention(action.AdminID, strconv.FormatInt(action.AdminID, 10)), html.EscapeString(formatUntil(action.UntilAt))))
	return nil
}
