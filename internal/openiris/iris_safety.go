package openiris

import (
	"database/sql"
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

var irisSafetySchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_safety_flags (chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('spam','scam')), reason TEXT NOT NULL, admin_id INTEGER NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(chat_id,user_id,kind))`,
	`CREATE TABLE IF NOT EXISTS iris_safety_log (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, kind TEXT NOT NULL, active INTEGER NOT NULL, reason TEXT NOT NULL, admin_id INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
}

func setIrisSafetyFlag(database *sql.DB, chatID, userID, adminID int64, kind, reason string, active bool) error {
	if userID <= 0 || (kind != "spam" && kind != "scam") {
		return errors.New("некорректная отметка")
	}
	if utf16Len(reason) > 500 || (active && strings.TrimSpace(reason) == "") {
		return errors.New("укажите причину с новой строки (до 500 символов)")
	}
	tx, err := database.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if active {
		_, err = tx.Exec(`INSERT INTO iris_safety_flags VALUES (?,?,?,?,?,?) ON CONFLICT(chat_id,user_id,kind) DO UPDATE SET reason=excluded.reason, admin_id=excluded.admin_id, created_at=excluded.created_at`, chatID, userID, kind, reason, adminID, time.Now().Unix())
	} else {
		_, err = tx.Exec(`DELETE FROM iris_safety_flags WHERE chat_id=? AND user_id=? AND kind=?`, chatID, userID, kind)
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO iris_safety_log(chat_id,user_id,kind,active,reason,admin_id,created_at) VALUES (?,?,?,?,?,?,?)`, chatID, userID, kind, active, reason, adminID, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func irisSafetyReason(chatID, userID int64, kind string) (string, error) {
	var reason string
	err := db.QueryRow(`SELECT reason FROM iris_safety_flags WHERE chat_id=? AND user_id=? AND kind=?`, chatID, userID, kind).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return reason, err
}

func handleIrisSafety(bot *telego.Bot, msg *telego.Message, text, key string) error {
	line, body, _ := strings.Cut(text, "\n")
	low := strings.ToLower(line)
	if key == "safety_manage" {
		if low == "+ирис антиспам" || low == "-ирис антиспам" || low == "+ирис спам" || low == "-ирис спам" {
			enabled := strings.HasPrefix(low, "+")
			_, err := db.Exec(`INSERT INTO iris_defaults VALUES (?, 'antispam', ?) ON CONFLICT(chat_id,setting) DO UPDATE SET value=excluded.value`, msg.Chat.ID, strconv.FormatBool(enabled))
			if err == nil {
				sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("🛡 Локальный антиспам OpenIris: %t. Внешние базы не используются.", enabled))
			}
			return err
		}
		parts := strings.Fields(line)
		targetID := resolveTarget(bot, msg, parts)
		if targetID <= 0 {
			return errors.New("укажите ID, известный @username или ответьте на сообщение")
		}
		// Local flags must not be a way to bypass moderation hierarchy.
		if strings.HasPrefix(low, "+") {
			member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(msg.Chat.ID), UserID: targetID})
			if err != nil {
				return errors.New("не удалось проверить права цели в Telegram")
			}
			if member.MemberStatus() == telego.MemberStatusCreator || member.MemberStatus() == telego.MemberStatusAdministrator || targetID == msg.From.ID || targetID == vipAdminID || getUserRank(targetID, msg.Chat.ID, bot) >= getUserRank(msg.From.ID, msg.Chat.ID, bot) {
				return errors.New("нельзя пометить себя, администратора Telegram или модератора равного/старшего ранга")
			}
		}
		kind := "scam"
		if strings.HasSuffix(strings.ToLower(parts[0]), "спам") {
			kind = "spam"
		}
		if err := setIrisSafetyFlag(db, msg.Chat.ID, targetID, msg.From.ID, kind, strings.TrimSpace(body), strings.HasPrefix(low, "+")); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ Локальная отметка обновлена; запись сохранена в журнале. Снятие отметки само по себе не снимает бан.")
		return nil
	}
	if low == "антиспам" {
		var enabled string
		err := db.QueryRow(`SELECT value FROM iris_defaults WHERE chat_id=? AND setting='antispam'`, msg.Chat.ID).Scan(&enabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("🛡 Локальный антиспам OpenIris: %t (по умолчанию включён).\n+спам/-спам, +скам/-скам — отметки с причиной с новой строки.\nСпамлист, скамлист, лог безопасности.\nАвтобан действует только по локальным spam-отметкам. Наличие ссылки само по себе не приводит к бану.", enabled != "false"))
		return nil
	}
	if irisStarts(low, "проверить спам", "проверить скам") {
		parts := strings.Fields(line)
		targetID := resolveTarget(bot, msg, append([]string{"check"}, parts[2:]...))
		if targetID <= 0 {
			targetID = msg.From.ID
		}
		out := fmt.Sprintf("🛡 <b>Локальная база OpenIris</b>\nID: %d", targetID)
		for _, kind := range []string{"spam", "scam"} {
			reason, err := irisSafetyReason(msg.Chat.ID, targetID, kind)
			if err != nil {
				return err
			}
			if reason == "" {
				reason = "нет отметки (это не гарантия безопасности)"
			}
			out += "\n" + kind + ": " + html.EscapeString(reason)
		}
		sendMsg(bot, msg.Chat.ID, out)
		return nil
	}
	page := 1
	fields := strings.Fields(line)
	if n, err := strconv.Atoi(fields[len(fields)-1]); err == nil && n > 0 {
		page = min(n, 1000000)
	}
	var rows *sql.Rows
	var err error
	if irisStarts(low, "лог безопасности") {
		rows, err = db.Query(`SELECT user_id,kind,reason,admin_id,active FROM iris_safety_log WHERE chat_id=? ORDER BY id DESC LIMIT 5 OFFSET ?`, msg.Chat.ID, (page-1)*5)
	} else {
		kind := "spam"
		if irisStarts(low, "скамлист") {
			kind = "scam"
		}
		rows, err = db.Query(`SELECT user_id,kind,reason,admin_id,1 FROM iris_safety_flags WHERE chat_id=? AND kind=? ORDER BY created_at DESC,user_id LIMIT 5 OFFSET ?`, msg.Chat.ID, kind, (page-1)*5)
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	out := fmt.Sprintf("🛡 Локальная база OpenIris — страница %d", page)
	for rows.Next() {
		var userID, adminID int64
		var kind, reason string
		var active bool
		if err := rows.Scan(&userID, &kind, &reason, &adminID, &active); err != nil {
			return err
		}
		out += fmt.Sprintf("\n%d: %s=%t; модератор %d\n%s", userID, kind, active, adminID, html.EscapeString(reason))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sendMsg(bot, msg.Chat.ID, out)
	return nil
}

// Called before bridging/command execution, and on joins. Failures never count
// as a successful ban; Telegram admins and local moderators are exempt.
func enforceIrisAntispam(bot *telego.Bot, chat telego.Chat, user *telego.User) bool {
	if user == nil || user.IsBot || user.ID == vipAdminID {
		return false
	}
	var enabled string
	err := db.QueryRow(`SELECT value FROM iris_defaults WHERE chat_id=? AND setting='antispam'`, chat.ID).Scan(&enabled)
	if (err != nil && !errors.Is(err, sql.ErrNoRows)) || enabled == "false" {
		return false
	}
	reason, err := irisSafetyReason(chat.ID, user.ID, "spam")
	if err != nil || reason == "" {
		return false
	}
	var rank int
	if err := db.QueryRow(`SELECT rank FROM users WHERE chat_id=? AND user_id=?`, chat.ID, user.ID).Scan(&rank); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if rank > 0 {
		return false
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(chat.ID), UserID: user.ID})
	if err != nil || member.MemberStatus() == telego.MemberStatusCreator || member.MemberStatus() == telego.MemberStatusAdministrator {
		return false
	}
	// Reuse the existing action history, and don't repeatedly ban on queued messages.
	var active int
	if err := db.QueryRow(`SELECT COUNT(*) FROM moderation_actions WHERE chat_id=? AND user_id=? AND action_type='ban' AND status='active'`, chat.ID, user.ID).Scan(&active); err != nil {
		return false
	}
	if member.MemberStatus() == telego.MemberStatusBanned && active > 0 {
		return true
	}
	if err := bot.BanChatMember(&telego.BanChatMemberParams{ChatID: tu.ID(chat.ID), UserID: user.ID}); err != nil {
		log.Printf("OpenIris local antispam: ban failed for %d: %v", user.ID, err)
		return true // Do not bridge known spam even when Telegram rights are missing.
	}
	adminID := int64(0)
	if meUser != nil {
		adminID = meUser.ID
	}
	now := time.Now().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO moderation_actions(chat_id,user_id,username,display_name,action_type,status,reason,admin_id,created_at,updated_at) VALUES (?,?,?,?, 'ban','active',?,?,?,?)`, chat.ID, user.ID, normalizeUsername(user.Username), user.FirstName, "Локальный антиспам: "+reason, adminID, now, now); err != nil {
		log.Printf("OpenIris local antispam: could not record successful ban: %v", err)
	}
	sendMsg(bot, chat.ID, fmt.Sprintf("🛡 %s заблокирован локальным антиспамом OpenIris.\n%s", getMention(user.ID, user.FirstName), html.EscapeString(reason)))
	return true
}
