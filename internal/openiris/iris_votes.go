package openiris

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

var irisVotesSchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_command_votes (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, thread_id INTEGER NOT NULL, source_message_id INTEGER NOT NULL, author_id INTEGER NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('command','ban')), target_id INTEGER NOT NULL DEFAULT 0, threshold INTEGER NOT NULL CHECK(threshold BETWEEN 1 AND 100), min_rank INTEGER NOT NULL CHECK(min_rank BETWEEN 0 AND 5), payload TEXT NOT NULL, command_key TEXT NOT NULL, context TEXT NOT NULL, message_id INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL DEFAULT 'publishing', created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, last_error TEXT NOT NULL DEFAULT '', UNIQUE(chat_id,source_message_id))`,
	`CREATE INDEX IF NOT EXISTS iris_command_votes_chat ON iris_command_votes(chat_id,status,expires_at)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS iris_command_votes_ban ON iris_command_votes(chat_id,target_id) WHERE kind='ban' AND status IN ('publishing','open','evaluating','executing')`,
	`CREATE TABLE IF NOT EXISTS iris_vote_ballots (vote_id INTEGER NOT NULL, user_id INTEGER NOT NULL, choice INTEGER NOT NULL CHECK(choice IN (-1,1)), created_at INTEGER NOT NULL, PRIMARY KEY(vote_id,user_id))`,
}

var irisVoteLocks [64]sync.Mutex

type irisCommandVote struct {
	ID, ChatID, AuthorID, TargetID                           int64
	ThreadID, SourceMessageID, MessageID, Threshold, MinRank int
	Kind, Payload, Key, Context, Status, LastError           string
	CreatedAt, ExpiresAt                                     int64
}

func irisVoteCommandKey(text string) string {
	line, _, _ := strings.Cut(strings.ToLower(text), "\n")
	line = strings.TrimSpace(line)
	switch {
	case irisStarts(line, "+гк"):
		return "vote_start"
	case irisStarts(line, "-гк", "гб стоп"):
		return "vote_cancel"
	case irisStarts(line, "гб список", "гб инфо", "гк список", "гк инфо"):
		return "vote_view"
	case irisStarts(line, "гк за", "гк против", "гк убрать", "гк проверить"):
		return "vote_cast"
	case irisStarts(line, "гб"):
		return "ban_vote_start"
	}
	return ""
}

func parseIrisCommandVote(text string) (int, int, string, error) {
	// Split only the header tokens. Preserve case, whitespace and multiline
	// payloads rather than flattening note bodies or moderation reasons.
	fields := strings.Fields(text)
	if len(fields) < 3 {
		return 0, 0, "", errors.New("формат: +гк {1…100 голосов} [0…5 ранг] {команда}")
	}
	threshold, err := strconv.Atoi(fields[1])
	if err != nil || threshold < 1 || threshold > 100 {
		return 0, 0, "", errors.New("число голосов: 1…100")
	}
	rest := strings.TrimSpace(strings.TrimSpace(text)[len(fields[0]):])
	rest = strings.TrimSpace(rest[len(fields[1]):])
	rank := 0
	if n, err := strconv.Atoi(fields[2]); err == nil {
		if n < 0 || n > 5 {
			return 0, 0, "", errors.New("ранг голосующих: 0…5")
		}
		rank = n
		rest = strings.TrimSpace(rest[len(fields[2]):])
	}
	if rest == "" || utf16Len(rest) > 4000 {
		return 0, 0, "", errors.New("нужна команда до 4000 UTF-16 символов")
	}
	return threshold, rank, rest, nil
}

// Explicitly opt command families in. Deferred bearer codes, payments, panels,
// nested automation, profile privacy and dynamically defined RP are not votes.
func irisVotableCommand(payload string) (string, string, error) {
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	text := normalizeIrisCommand(payload, username)
	if text == "" || normalizeIrisCommand(text, username) != text {
		return "", "", errors.New("используйте один префикс команды, адресованный этому боту")
	}
	key := irisExtensionKey(text)
	if key == "" {
		key = identifyCommandKey(strings.ToLower(text), strings.ToLower(firstField(text)))
	}
	switch key {
	case "ping", "info", "rules_view", "who_admin", "who_vip", "chat_info",
		"ban", "mute", "kick", "warn", "unban", "unmute", "return", "pin", "delete_message",
		"banlist", "mutelist", "warnlist", "kicklist", "summon_mods",
		"rules_set", "welcome_set", "chat_settings", "notes_manage", "notes_view", "notes_list",
		"themes", "themes_view":
		return text, key, nil
	}
	return "", "", errors.New("эта команда не поддерживает голосования; доступны модерация, правила, заметки, темы и информация о чате")
}

func irisVoteMemberRank(bot *telego.Bot, chatID, userID int64) (int, bool, error) {
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(chatID), UserID: userID})
	if err != nil || member == nil {
		return 0, false, errors.New("не удалось проверить участие в чате; попробуйте позже")
	}
	if member.MemberUser().ID != userID || member.MemberUser().IsBot {
		return 0, false, nil
	}
	active := false
	switch member.MemberStatus() {
	case telego.MemberStatusCreator, telego.MemberStatusAdministrator, telego.MemberStatusMember:
		active = true
	case telego.MemberStatusRestricted:
		if m, ok := member.(*telego.ChatMemberRestricted); ok {
			active = m.IsMember
		}
	}
	if !active {
		return 0, false, nil
	}
	var rank int
	err = db.QueryRow(`SELECT rank FROM users WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&rank)
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	if rank <= 0 && member.MemberStatus() == telego.MemberStatusCreator {
		rank = 5
	}
	return rank, true, nil
}

func irisVoteHasAccess(chatID int64, key string, rank int) bool {
	enabled, minRank := getCommandSetting(chatID, key)
	return enabled && rank >= minRank
}

func (vote irisCommandVote) startKey() string {
	if vote.Kind == "ban" {
		return "ban_vote_start"
	}
	return "vote_start"
}

func createIrisCommandVote(database *sql.DB, vote irisCommandVote, now time.Time) (int64, error) {
	if vote.AuthorID <= 0 || vote.ChatID == 0 || vote.ThreadID < 0 || vote.SourceMessageID <= 0 || vote.Threshold < 1 || vote.Threshold > 100 || vote.MinRank < 0 || vote.MinRank > 5 || (vote.Kind != "command" && vote.Kind != "ban") || strings.TrimSpace(vote.Payload) == "" || utf16Len(vote.Payload) > 4000 {
		return 0, errors.New("некорректные параметры голосования")
	}
	// Expired bans must not occupy the partial unique index after a downtime.
	if _, err := database.Exec(`UPDATE iris_command_votes SET status='expired' WHERE chat_id=? AND status='open' AND expires_at<=?`, vote.ChatID, now.Unix()); err != nil {
		return 0, err
	}
	result, err := database.Exec(`INSERT INTO iris_command_votes(chat_id,thread_id,source_message_id,author_id,kind,target_id,threshold,min_rank,payload,command_key,context,created_at,expires_at)
		SELECT ?,?,?,?,?,?,?,?,?,?,?,?,? WHERE (SELECT COUNT(*) FROM iris_command_votes WHERE chat_id=? AND status IN ('publishing','open','evaluating','executing'))<20`,
		vote.ChatID, vote.ThreadID, vote.SourceMessageID, vote.AuthorID, vote.Kind, vote.TargetID, vote.Threshold, vote.MinRank, vote.Payload, vote.Key, vote.Context, now.Unix(), now.Add(24*time.Hour).Unix(), vote.ChatID)
	if err != nil {
		return 0, fmt.Errorf("не удалось создать голосование (возможно, голосование за этот бан уже открыто): %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return 0, errors.New("в чате уже открыто 20 голосований")
	}
	return result.LastInsertId()
}

func loadIrisCommandVote(database *sql.DB, chatID, id int64) (irisCommandVote, error) {
	var vote irisCommandVote
	err := database.QueryRow(`SELECT id,chat_id,thread_id,source_message_id,author_id,kind,target_id,threshold,min_rank,payload,command_key,context,message_id,status,created_at,expires_at,last_error FROM iris_command_votes WHERE chat_id=? AND id=?`, chatID, id).Scan(
		&vote.ID, &vote.ChatID, &vote.ThreadID, &vote.SourceMessageID, &vote.AuthorID, &vote.Kind, &vote.TargetID, &vote.Threshold, &vote.MinRank, &vote.Payload, &vote.Key, &vote.Context, &vote.MessageID, &vote.Status, &vote.CreatedAt, &vote.ExpiresAt, &vote.LastError)
	if err == sql.ErrNoRows {
		err = errors.New("голосование не найдено в этом чате")
	}
	return vote, err
}

func castIrisVote(database *sql.DB, chatID, id, userID int64, choice int, now time.Time) error {
	if userID <= 0 || (choice != -1 && choice != 0 && choice != 1) {
		return errors.New("некорректный голос")
	}
	if choice == 0 {
		_, err := database.Exec(`DELETE FROM iris_vote_ballots WHERE vote_id=? AND user_id=? AND EXISTS(SELECT 1 FROM iris_command_votes WHERE id=? AND chat_id=? AND status='open' AND expires_at>?)`, id, userID, id, chatID, now.Unix())
		return err
	}
	result, err := database.Exec(`INSERT INTO iris_vote_ballots(vote_id,user_id,choice,created_at)
		SELECT ?,?,?,? WHERE EXISTS(SELECT 1 FROM iris_command_votes WHERE id=? AND chat_id=? AND status='open' AND expires_at>?)
		AND ((SELECT COUNT(*) FROM iris_vote_ballots WHERE vote_id=?)<200 OR EXISTS(SELECT 1 FROM iris_vote_ballots WHERE vote_id=? AND user_id=?))
		ON CONFLICT(vote_id,user_id) DO UPDATE SET choice=excluded.choice,created_at=excluded.created_at`, id, userID, choice, now.Unix(), id, chatID, now.Unix(), id, id, userID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return errors.New("голосование закрыто, истекло либо достигнут лимит 200 голосующих")
	}
	return nil
}

// One conditional write claims the side effect across callbacks/processes.
// No uncertain execution is retried after a crash.
func claimIrisCommandVote(database *sql.DB, chatID, id int64, now time.Time) (bool, error) {
	result, err := database.Exec(`UPDATE iris_command_votes SET status='evaluating' WHERE chat_id=? AND id=? AND status='open' AND expires_at>?
		AND ((SELECT COUNT(*) FROM iris_vote_ballots WHERE vote_id=? AND choice=1)>=threshold OR (SELECT COUNT(*) FROM iris_vote_ballots WHERE vote_id=? AND choice=-1)>=threshold)`, chatID, id, now.Unix(), id, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func irisVoteSnapshot(msg *telego.Message, payload string, key string) (string, string, int64, error) {
	ctx := irisTimerContext{Chat: msg.Chat, User: *msg.From, ThreadID: msg.MessageThreadID, MessageID: msg.MessageID}
	if reply := msg.ReplyToMessage; reply != nil {
		if reply.Chat.ID != 0 && reply.Chat.ID != msg.Chat.ID {
			return payload, "", 0, errors.New("ответ должен быть из этого чата")
		}
		ctx.Reply = &telego.Message{MessageID: reply.MessageID, MessageThreadID: reply.MessageThreadID, Date: reply.Date, Chat: reply.Chat, From: reply.From, SenderChat: reply.SenderChat}
	}
	targetID := int64(0)
	switch key {
	case "ban", "mute", "kick", "warn", "unban", "unmute", "return":
		parts, reason := parseModerationInput(payload)
		id, _, remaining, reply, ok := parseTargetReference(msg.Chat.ID, msg, parts)
		if !ok || id <= 0 {
			return payload, "", 0, errors.New("укажите известного боту участника: ответ, ID или @username")
		}
		targetID = id
		if !reply {
			payload = parts[0] + " " + strconv.FormatInt(id, 10)
			if len(remaining) > 0 {
				payload += " " + strings.Join(remaining, " ")
			}
			payload += "\n" + reason
		}
	}
	data, err := json.Marshal(ctx)
	return payload, string(data), targetID, err
}
