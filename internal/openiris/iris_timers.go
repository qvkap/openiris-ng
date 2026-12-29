package openiris

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

var irisTimezone = time.FixedZone("MSK", 3*60*60)

type irisTimerContext struct {
	Chat      telego.Chat     `json:"chat"`
	User      telego.User     `json:"user"`
	Reply     *telego.Message `json:"reply,omitempty"`
	ThreadID  int             `json:"thread_id,omitempty"`
	MessageID int             `json:"message_id,omitempty"`
}

type irisTimer struct {
	ID, ChatID, UserID int64
	Payload, Context   string
}

func parseIrisTimerDate(input string, now time.Time) (time.Time, error) {
	now = now.In(irisTimezone)
	for _, layout := range []string{"02.01.2006 15:04", "02.01.06 15:04", "02.01.2006", "02.01.06"} {
		if parsed, err := time.ParseInLocation(layout, input, irisTimezone); err == nil {
			return parsed, nil
		}
	}
	if parsed, err := time.ParseInLocation("02.01 15:04", input, irisTimezone); err == nil {
		date := time.Date(now.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), 0, 0, irisTimezone)
		if date.Month() != parsed.Month() || date.Day() != parsed.Day() {
			return time.Time{}, errors.New("такой даты нет в текущем году; укажите год явно")
		}
		if !date.After(now) {
			date = date.AddDate(1, 0, 0)
			if date.Month() != parsed.Month() || date.Day() != parsed.Day() {
				return time.Time{}, errors.New("такой даты нет в следующем году; укажите год явно")
			}
		}
		return date, nil
	}
	if parsed, err := time.ParseInLocation("15:04", input, irisTimezone); err == nil {
		date := time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), 0, 0, irisTimezone)
		if !date.After(now) {
			date = date.AddDate(0, 0, 1)
		}
		return date, nil
	}
	return time.Time{}, errors.New("дата: дд.мм.гг чч:мм, дд.мм чч:мм или чч:мм (МСК)")
}

func createIrisTimer(database *sql.DB, chatID, userID int64, dueAt, now time.Time, payload, snapshot string) (int64, error) {
	if dueAt.Sub(now) < time.Minute || dueAt.Sub(now) > 365*24*time.Hour {
		return 0, errors.New("срок таймера: от 1 минуты до 1 года")
	}
	if strings.TrimSpace(payload) == "" || utf16Len(payload) > 4000 {
		return 0, errors.New("после переноса строки нужен текст или команда, до 4000 символов")
	}
	result, err := database.Exec(`INSERT INTO iris_timers(chat_id, user_id, due_at, payload, context)
		SELECT ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM iris_timers WHERE chat_id = ? AND status IN ('pending', 'running')) < 5`,
		chatID, userID, dueAt.Unix(), payload, snapshot, chatID)
	if err != nil {
		return 0, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return 0, errors.New("в чате уже установлено 5 таймеров")
	}
	return result.LastInsertId()
}

func handleIrisTimers(bot *telego.Bot, msg *telego.Message, text string) error {
	line, payload, _ := strings.Cut(text, "\n")
	low := strings.ToLower(line)
	parts := strings.Fields(line)
	if low == "таймеры" {
		rows, err := db.Query(`SELECT id, due_at, payload FROM iris_timers WHERE chat_id = ? AND user_id = ? AND status = 'pending' ORDER BY due_at`, msg.Chat.ID, msg.From.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "⏰ Ваши таймеры (МСК):\n"
		for rows.Next() {
			var id, dueAt int64
			var payload string
			if err := rows.Scan(&id, &dueAt, &payload); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%d. %s — %s", id, time.Unix(dueAt, 0).In(irisTimezone).Format("02.01.2006 15:04"), safeSubstring(payload, 200))
		}
		sendMsgPlain(bot, msg.Chat.ID, out)
		return rows.Err()
	}
	if low == "сбросить таймеры" {
		if getUserRank(msg.From.ID, msg.Chat.ID, bot) < 5 {
			return errors.New("сбросить все таймеры может только создатель")
		}
		_, err := db.Exec(`UPDATE iris_timers SET status = 'cancelled' WHERE chat_id = ? AND status = 'pending'`, msg.Chat.ID)
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ | Таймеры отменены.")
		}
		return err
	}
	if irisStarts(low, "-таймер") {
		if len(parts) != 2 {
			return errors.New("формат: -таймер {номер}")
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			return errors.New("некорректный номер таймера")
		}
		where := "chat_id = ? AND id = ? AND status = 'pending'"
		args := []any{msg.Chat.ID, id}
		if getUserRank(msg.From.ID, msg.Chat.ID, bot) < 5 {
			where += " AND user_id = ?"
			args = append(args, msg.From.ID)
		}
		if err := irisRequireAffected(db.Exec(`UPDATE iris_timers SET status = 'cancelled' WHERE `+where, args...)); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ | Таймер отменён.")
		return nil
	}
	if getUserRank(msg.From.ID, msg.Chat.ID, bot) < 1 && !isVip(msg.From.ID, msg.Chat.ID) {
		return errors.New("для установки таймера нужен ранг 1 или VIP")
	}
	now := time.Now()
	var due time.Time
	switch {
	case irisStarts(low, "таймер через"):
		duration := parseTime(strings.TrimSpace(line[len("таймер через"):]))
		due = now.Add(duration)
	case irisStarts(low, "таймер на"):
		var err error
		due, err = parseIrisTimerDate(strings.TrimSpace(line[len("таймер на"):]), now)
		if err != nil {
			return err
		}
	default:
		return errors.New("формат: таймер через {период} или таймер на {дд.мм.гг чч:мм}, затем текст с новой строки")
	}
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	if irisExtensionKey(normalizeIrisCommand(payload, username)) == "timer" {
		return errors.New("таймер не может управлять другими таймерами")
	}
	snapshot := irisTimerContext{Chat: msg.Chat, User: *msg.From, ThreadID: msg.MessageThreadID, MessageID: msg.MessageID}
	if reply := msg.ReplyToMessage; reply != nil {
		snapshot.Reply = &telego.Message{MessageID: reply.MessageID, Chat: reply.Chat, From: reply.From}
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	id, err := createIrisTimer(db, msg.Chat.ID, msg.From.ID, due, now, payload, string(data))
	if err == nil {
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("⏰ | Таймер №%d: %s МСК.", id, due.In(irisTimezone).Format("02.01.2006 15:04")))
	}
	return err
}

func claimIrisTimers(database *sql.DB, now time.Time) ([]irisTimer, error) {
	rows, err := database.Query(`SELECT id, chat_id, user_id, payload, context FROM iris_timers WHERE status = 'pending' AND due_at <= ? ORDER BY due_at, id LIMIT 20`, now.Unix())
	if err != nil {
		return nil, err
	}
	var candidates []irisTimer
	for rows.Next() {
		var timer irisTimer
		if err := rows.Scan(&timer.ID, &timer.ChatID, &timer.UserID, &timer.Payload, &timer.Context); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, timer)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var claimed []irisTimer
	for _, timer := range candidates {
		result, err := database.Exec(`UPDATE iris_timers SET status = 'running' WHERE id = ? AND status = 'pending'`, timer.ID)
		if err != nil {
			return claimed, err
		}
		if n, _ := result.RowsAffected(); n == 1 {
			claimed = append(claimed, timer)
		}
	}
	return claimed, nil
}

func runIrisTimer(bot *telego.Bot, timer irisTimer) error {
	var snapshot irisTimerContext
	if err := json.Unmarshal([]byte(timer.Context), &snapshot); err != nil {
		return err
	}
	if timer.ChatID != allowedChatID || snapshot.User.ID != timer.UserID || snapshot.Chat.ID != timer.ChatID {
		return errors.New("недопустимый контекст таймера")
	}
	msg := &telego.Message{MessageID: snapshot.MessageID, Chat: snapshot.Chat, From: &snapshot.User, ReplyToMessage: snapshot.Reply, MessageThreadID: snapshot.ThreadID, Text: timer.Payload}
	// Recheck live permissions; a stored timer is not a capability to retain lost rights.
	if !canUserAccessCommand(timer.ChatID, timer.UserID, "timer", bot) || (getUserRank(timer.UserID, timer.ChatID, bot) < 1 && !isVip(timer.UserID, timer.ChatID)) {
		return errors.New("у автора таймера больше нет доступа")
	}
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	if irisExtensionKey(normalizeIrisCommand(timer.Payload, username)) == "timer" {
		return errors.New("вложенные таймеры запрещены")
	}
	if !dispatchIrisText(bot, msg, timer.Payload) {
		_, err := bot.SendMessage(&telego.SendMessageParams{ChatID: tu.ID(timer.ChatID), MessageThreadID: snapshot.ThreadID, Text: timer.Payload})
		return err
	}
	return nil
}

func startIrisTimerWorker(bot *telego.Bot) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	// Do not replay an uncertain side effect after a process crash.
	if _, err := db.Exec(`UPDATE iris_timers SET status = 'failed', last_error = 'interrupted; not replayed' WHERE status = 'running'`); err != nil {
		log.Printf("timers recovery: %v", err)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				timers, err := claimIrisTimers(db, now)
				if err != nil {
					log.Printf("timers claim: %v", err)
				}
				for _, timer := range timers {
					status, lastError := "done", ""
					if err := runIrisTimer(bot, timer); err != nil {
						status, lastError = "failed", err.Error()
						sendMsgPlain(bot, timer.ChatID, fmt.Sprintf("❌ | Таймер №%d: %s", timer.ID, lastError))
					}
					if _, err := db.Exec(`UPDATE iris_timers SET status = ?, last_error = ? WHERE id = ? AND status = 'running'`, status, lastError, timer.ID); err != nil {
						log.Printf("timers finish: %v", err)
					}
				}
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}
