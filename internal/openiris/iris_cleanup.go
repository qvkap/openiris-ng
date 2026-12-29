package openiris

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

var irisCleanupSchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_message_index (chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, thread_id INTEGER NOT NULL DEFAULT 0, user_id INTEGER NOT NULL DEFAULT 0, sent_at INTEGER NOT NULL, PRIMARY KEY(chat_id,message_id))`,
	`CREATE INDEX IF NOT EXISTS iris_message_index_recent ON iris_message_index(chat_id,thread_id,sent_at,message_id)`,
	`CREATE INDEX IF NOT EXISTS iris_message_index_expiry ON iris_message_index(sent_at)`,
	`CREATE TABLE IF NOT EXISTS iris_cleanup_runs (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, admin_id INTEGER NOT NULL, command_message_id INTEGER NOT NULL, requested INTEGER NOT NULL, attempted INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'running', last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS iris_cleanup_cooldown (chat_id INTEGER PRIMARY KEY, started_at INTEGER NOT NULL)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS iris_cleanup_message ON iris_cleanup_runs(chat_id,command_message_id)`,
}

// No message bodies are retained. Telegram has no Bot API chat-history method;
// an index of observed IDs avoids guessing IDs or deleting another forum topic.
func indexIrisMessage(msg *telego.Message, now time.Time) error {
	if msg.MessageID <= 0 || msg.Date <= 0 {
		return nil
	}
	var userID int64
	if msg.From != nil {
		userID = msg.From.ID
	}
	_, err := db.Exec(`INSERT OR IGNORE INTO iris_message_index VALUES (?,?,?,?,?)`, msg.Chat.ID, msg.MessageID, msg.MessageThreadID, userID, msg.Date)
	if err != nil {
		return err
	}
	_, err = db.Exec(`DELETE FROM iris_message_index WHERE sent_at<?`, now.Add(-48*time.Hour).Unix())
	return err
}

type irisCleanupPlan struct {
	IDs         []int
	Quiet, Mass bool
	Requested   int
}

func planIrisCleanup(database *sql.DB, msg *telego.Message, text string, now time.Time) (irisCleanupPlan, error) {
	plan := irisCleanupPlan{}
	if msg.MessageID <= 0 {
		return plan, errors.New("неизвестен номер сообщения команды")
	}
	parts := strings.Fields(strings.ToLower(text))
	if len(parts) == 0 {
		return plan, errors.New("-смс [1…100] [тихо]; пург [1…100] [тихо] ответом")
	}
	args := parts[1:]
	if len(args) > 0 && args[len(args)-1] == "тихо" {
		plan.Quiet = true
		args = args[:len(args)-1]
	}
	if len(args) > 1 {
		return plan, errors.New("-смс [1…100] [тихо]; пург [1…100] [тихо] ответом")
	}
	count := 0
	if len(args) == 1 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 || n > 100 {
			return plan, errors.New("за одну чистку можно запросить от 1 до 100 сообщений")
		}
		count = n
	}
	if parts[0] == "-смс" && count == 0 {
		if msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID <= 0 {
			return plan, errors.New("для удаления одного сообщения нужен ответ")
		}
		reply := msg.ReplyToMessage
		if reply.Chat.ID != 0 && reply.Chat.ID != msg.Chat.ID {
			return plan, errors.New("цель находится в другом чате")
		}
		if reply.MessageThreadID != msg.MessageThreadID {
			return plan, errors.New("сообщение для удаления должно находиться в той же теме форума")
		}
		if reply.Date <= 0 || reply.Date <= now.Add(-48*time.Hour).Unix() {
			return plan, errors.New("нельзя удалить сообщение старше 48 часов или с неизвестной датой")
		}
		if reply.MessageID >= msg.MessageID {
			return plan, errors.New("некорректная цель удаления")
		}
		plan.IDs = []int{reply.MessageID, msg.MessageID}
		plan.Requested = 1
		return plan, nil
	}
	plan.Mass = true
	plan.Requested = count
	var rows *sql.Rows
	var err error
	if parts[0] == "пург" {
		if msg.ReplyToMessage == nil || msg.ReplyToMessage.MessageID <= 0 || msg.ReplyToMessage.MessageID >= msg.MessageID {
			return plan, errors.New("пург нужно отправить ответом на более раннее сообщение")
		}
		if msg.ReplyToMessage.Chat.ID != 0 && msg.ReplyToMessage.Chat.ID != msg.Chat.ID {
			return plan, errors.New("цель находится в другом чате")
		}
		if msg.ReplyToMessage.MessageThreadID != msg.MessageThreadID {
			return plan, errors.New("отметка пург должна находиться в той же теме форума")
		}
		// Below the marked message, excluding the anchor and command itself.
		limit := 101
		if count > 0 {
			limit = count
		}
		rows, err = database.Query(`SELECT message_id FROM iris_message_index WHERE chat_id=? AND thread_id=? AND message_id>? AND message_id<? AND sent_at>? ORDER BY message_id LIMIT ?`, msg.Chat.ID, msg.MessageThreadID, msg.ReplyToMessage.MessageID, msg.MessageID, now.Add(-48*time.Hour).Unix(), limit)
	} else if parts[0] == "-смс" {
		rows, err = database.Query(`SELECT message_id FROM iris_message_index WHERE chat_id=? AND thread_id=? AND message_id<? AND sent_at>? ORDER BY message_id DESC LIMIT ?`, msg.Chat.ID, msg.MessageThreadID, msg.MessageID, now.Add(-48*time.Hour).Unix(), count)
	} else {
		return plan, errors.New("неизвестная команда чистки")
	}
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return plan, err
		}
		plan.IDs = append(plan.IDs, id)
	}
	if err := rows.Err(); err != nil {
		return plan, err
	}
	if len(plan.IDs) > 100 {
		return plan, errors.New("ниже отметки больше 100 известных сообщений; укажите «пург 100» и повторите после паузы")
	}
	if len(plan.IDs) == 0 {
		return plan, errors.New("в этой теме нет известных боту сообщений за последние 48 часов в указанном диапазоне")
	}
	if count == 0 {
		plan.Requested = len(plan.IDs)
	}
	plan.IDs = append(plan.IDs, msg.MessageID)
	return plan, nil
}

func claimIrisCleanup(database *sql.DB, chatID, adminID int64, messageID, requested int, now time.Time) (int64, error) {
	tx, err := database.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT INTO iris_cleanup_cooldown VALUES (?,?) ON CONFLICT(chat_id) DO UPDATE SET started_at=excluded.started_at WHERE started_at<=?`, chatID, now.Unix(), now.Add(-3*time.Minute).Unix())
	if err != nil {
		return 0, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return 0, errors.New("массовая чистка доступна раз в 3 минуты на чат")
	}
	result, err = tx.Exec(`INSERT INTO iris_cleanup_runs(chat_id,admin_id,command_message_id,requested,created_at) VALUES (?,?,?,?,?)`, chatID, adminID, messageID, requested, now.Unix())
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func handleIrisCleanup(bot *telego.Bot, msg *telego.Message, text string) error {
	now := time.Now()
	plan, err := planIrisCleanup(db, msg, text, now)
	if err != nil {
		return err
	}
	me := meUser
	if me == nil {
		me, err = bot.GetMe()
		if err != nil || me == nil {
			return errors.New("не удалось определить ID бота")
		}
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(msg.Chat.ID), UserID: me.ID})
	if err != nil || member == nil {
		return errors.New("не удалось проверить право бота удалять сообщения")
	}
	allowed := member.MemberStatus() == telego.MemberStatusCreator
	if admin, ok := member.(*telego.ChatMemberAdministrator); ok {
		allowed = admin.CanDeleteMessages
	}
	if !allowed {
		return errors.New("боту нужно право администратора на удаление сообщений")
	}
	var runID int64
	if plan.Mass {
		runID, err = claimIrisCleanup(db, msg.Chat.ID, msg.From.ID, msg.MessageID, plan.Requested, now)
		if err != nil {
			return err
		}
	}
	attempted := 0
	for offset := 0; offset < len(plan.IDs); offset += 100 {
		batch := plan.IDs[offset:min(offset+100, len(plan.IDs))]
		if err = bot.DeleteMessages(&telego.DeleteMessagesParams{ChatID: tu.ID(msg.Chat.ID), MessageIDs: batch}); err != nil {
			break
		}
		attempted += len(batch)
		for _, id := range batch {
			quoteRecent.forget(msg.Chat.ID, id, now)
			if _, indexErr := db.Exec(`DELETE FROM iris_message_index WHERE chat_id=? AND message_id=?`, msg.Chat.ID, id); indexErr != nil {
				err = fmt.Errorf("Telegram принял удаление, но индекс не обновлён: %w", indexErr)
				break
			}
		}
		if err != nil {
			break
		}
	}
	if runID != 0 {
		status, lastError := "done", ""
		if err != nil {
			status, lastError = "failed", err.Error()
		}
		if _, saveErr := db.Exec(`UPDATE iris_cleanup_runs SET attempted=?,status=?,last_error=? WHERE id=?`, attempted, status, lastError, runID); saveErr != nil {
			return fmt.Errorf("не удалось сохранить результат чистки: %w", saveErr)
		}
	}
	if err != nil {
		return fmt.Errorf("Telegram не подтвердил удаление очередной партии; ранее подтвердил запросы для %d ID. Чистка не повторяется автоматически", attempted)
	}
	if !plan.Quiet && plan.Mass {
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("🧹 Telegram принял удаление %d известных ID и команды (запрошено до %d сообщений). Точное число реально удалённых сообщений API не возвращает.", len(plan.IDs)-1, plan.Requested))
	}
	return nil
}
