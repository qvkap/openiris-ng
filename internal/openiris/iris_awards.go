package openiris

import (
	"database/sql"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

var irisAwardsSchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_awards (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, admin_id INTEGER NOT NULL, degree INTEGER NOT NULL CHECK(degree BETWEEN 1 AND 8), description TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL DEFAULT 0, revoked_by INTEGER NOT NULL DEFAULT 0, revoked_at INTEGER NOT NULL DEFAULT 0)`,
	`CREATE INDEX IF NOT EXISTS iris_awards_user ON iris_awards(chat_id,user_id,revoked_at,expires_at)`,
	`CREATE TABLE IF NOT EXISTS iris_awarders (chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, max_degree INTEGER NOT NULL CHECK(max_degree BETWEEN 1 AND 8), admin_id INTEGER NOT NULL, PRIMARY KEY(chat_id,user_id))`,
	`CREATE TABLE IF NOT EXISTS iris_awarder_log (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, max_degree INTEGER NOT NULL, admin_id INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
}

func irisRankAwardDegree(rank int) int {
	if rank >= 5 {
		return 8
	}
	return max(0, rank)
}

func irisAwardDegree(chatID, userID int64, rank int) (int, error) {
	var degree int
	err := db.QueryRow(`SELECT max_degree FROM iris_awarders WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&degree)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return max(degree, irisRankAwardDegree(rank)), nil
}

func setIrisAwarder(database *sql.DB, chatID, userID, adminID int64, degree int) error {
	if userID <= 0 || degree < 0 || degree > 8 {
		return errors.New("некорректный награждающий или степень")
	}
	tx, err := database.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if degree == 0 {
		_, err = tx.Exec(`DELETE FROM iris_awarders WHERE chat_id=? AND user_id=?`, chatID, userID)
	} else {
		_, err = tx.Exec(`INSERT INTO iris_awarders VALUES (?,?,?,?) ON CONFLICT(chat_id,user_id) DO UPDATE SET max_degree=excluded.max_degree,admin_id=excluded.admin_id`, chatID, userID, degree, adminID)
	}
	if err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM iris_awarders WHERE chat_id=?`, chatID).Scan(&count); err != nil {
		return err
	}
	if count > 10 {
		return errors.New("максимум 10 назначенных награждающих на чат")
	}
	if _, err := tx.Exec(`INSERT INTO iris_awarder_log(chat_id,user_id,max_degree,admin_id,created_at) VALUES (?,?,?,?,?)`, chatID, userID, degree, adminID, time.Now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

func createIrisAward(database *sql.DB, chatID, userID, adminID int64, degree int, description string, expiresAt int64, now time.Time) (int64, error) {
	if userID <= 0 || adminID <= 0 || degree < 1 || degree > 8 || strings.TrimSpace(description) == "" || utf16Len(description) > 500 || (expiresAt != 0 && expiresAt <= now.Unix()) {
		return 0, errors.New("некорректная награда: степень 1…8, описание 1…500 символов, срок в будущем")
	}
	result, err := database.Exec(`INSERT INTO iris_awards(chat_id,user_id,admin_id,degree,description,created_at,expires_at) VALUES (?,?,?,?,?,?,?)`, chatID, userID, adminID, degree, description, now.Unix(), expiresAt)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func irisAwardTarget(msg *telego.Message, args []string) int64 {
	if len(args) == 1 {
		return resolveUser(msg.Chat.ID, args[0])
	}
	if len(args) == 0 && msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && !msg.ReplyToMessage.From.IsBot {
		return msg.ReplyToMessage.From.ID
	}
	return 0
}

func parseIrisAwardInput(msg *telego.Message, text string, now time.Time) (int64, int, string, int64, error) {
	line, description, hasBody := strings.Cut(text, "\n")
	if hasBody && strings.TrimSpace(description) == "" {
		return 0, 0, "", 0, errors.New("наградить [степень 1…8] [@user|ID] [удалить через период] + обязательное описание с новой строки; цель можно указать ответом")
	}
	args := strings.Fields(line)[1:]
	degree := 1
	if len(args) > 0 {
		if n, err := strconv.Atoi(args[0]); err == nil && n >= 1 && n <= 8 {
			degree = n
			args = args[1:]
		}
	}
	var expires int64
	if !hasBody {
		targetID := irisAwardTarget(msg, nil)
		if len(args) > 0 {
			if id := resolveUser(msg.Chat.ID, args[0]); id > 0 {
				targetID = id
				args = args[1:]
			} else if strings.HasPrefix(args[0], "@") || strings.Contains(args[0], "://") {
				return 0, 0, "", 0, errors.New("неизвестный получатель награды")
			}
		}
		description = strings.Join(args, " ")
		if irisStarts(strings.ToLower(description), "удалить через") {
			duration, rest := consumeIrisDuration(strings.TrimSpace(description[len("удалить через"):]))
			if duration < time.Minute || duration > 365*24*time.Hour {
				return 0, 0, "", 0, errors.New("срок награды: от минуты до 365 дней")
			}
			expires = now.Add(duration).Unix()
			description = rest
		}
		if targetID <= 0 || strings.TrimSpace(description) == "" {
			return 0, 0, "", 0, errors.New("укажите получателя и обязательное описание награды")
		}
		return targetID, degree, strings.TrimSpace(description), expires, nil
	}
	for i, arg := range args {
		if strings.EqualFold(arg, "удалить") {
			if len(args) < i+3 || !strings.EqualFold(args[i+1], "через") {
				return 0, 0, "", 0, errors.New("укажите «удалить через {период}» после цели")
			}
			duration := parseTime(strings.Join(args[i+2:], " "))
			if duration < time.Minute || duration > 365*24*time.Hour {
				return 0, 0, "", 0, errors.New("срок награды: от минуты до 365 дней")
			}
			expires = now.Add(duration).Unix()
			args = args[:i]
			break
		}
	}
	targetID := irisAwardTarget(msg, args)
	if targetID <= 0 {
		return 0, 0, "", 0, errors.New("укажите получателя: ответ, @username или ID; степень 1…8")
	}
	return targetID, degree, strings.TrimSpace(description), expires, nil
}

func revokeIrisAwards(database *sql.DB, chatID, actorID int64, actorRank, actorDegree int, where string, args []any, now time.Time) (int64, error) {
	qualified := ""
	switch where {
	case "user_id=?":
		qualified = "a.user_id=?"
	case "admin_id=?":
		qualified = "a.admin_id=?"
	case "id=? AND user_id=?":
		qualified = "a.id=? AND a.user_id=?"
	default:
		return 0, errors.New("неизвестный способ снятия наград")
	}
	tx, err := database.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Lock before examining all affected awards, so authorization and mutation
	// cannot race with another writer or a newly awarded protected medal.
	if _, err := tx.Exec(`UPDATE iris_awards SET id=id WHERE chat_id=? AND `+where, append([]any{chatID}, args...)...); err != nil {
		return 0, err
	}
	queryArgs := append([]any{chatID, now.Unix()}, args...)
	rows, err := tx.Query(`SELECT a.id,a.admin_id,a.degree,COALESCE(u.rank,0) FROM iris_awards a LEFT JOIN users u ON u.chat_id=a.chat_id AND u.user_id=a.admin_id WHERE a.chat_id=? AND a.revoked_at=0 AND (a.expires_at=0 OR a.expires_at>?) AND `+qualified, queryArgs...)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id, issuer int64
		var degree, issuerRank int
		if err := rows.Scan(&id, &issuer, &degree, &issuerRank); err != nil {
			rows.Close()
			return 0, err
		}
		if actorRank < 5 && issuer != actorID && (actorRank <= issuerRank || degree > actorDegree) {
			rows.Close()
			return 0, errors.New("нельзя снимать чужие награды равного/старшего модератора или недоступной вам степени")
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, errors.New("действующие награды не найдены")
	}
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE iris_awards SET revoked_by=?,revoked_at=? WHERE id=?`, actorID, now.Unix(), id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int64(len(ids)), nil
}

func handleIrisAwards(bot *telego.Bot, msg *telego.Message, text, key string) error {
	line, _, _ := strings.Cut(text, "\n")
	parts := strings.Fields(line)
	low := strings.ToLower(line)
	now := time.Now()
	if key == "awards_view" {
		if low == "кто награждающий" {
			rows, err := db.Query(`SELECT user_id,max_degree FROM iris_awarders WHERE chat_id=? ORDER BY max_degree DESC,user_id`, msg.Chat.ID)
			if err != nil {
				return err
			}
			defer rows.Close()
			out := "🏅 <b>Назначенные награждающие</b> (помимо прав по рангу)"
			for rows.Next() {
				var id int64
				var degree int
				if err := rows.Scan(&id, &degree); err != nil {
					return err
				}
				out += fmt.Sprintf("\n%d — до %d степени", id, degree)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			sendMsg(bot, msg.Chat.ID, out)
			return nil
		}
		mine := irisStarts(low, "мои награды")
		offset := 1
		if mine {
			offset = 2
		}
		args := parts[offset:]
		page := 1
		if len(args) >= 2 && strings.EqualFold(args[len(args)-2], "страница") {
			n, err := strconv.Atoi(args[len(args)-1])
			if err != nil || n < 1 || n > 1000000 {
				return errors.New("некорректная страница")
			}
			page = n
			args = args[:len(args)-2]
		}
		target := msg.From.ID
		if len(args) > 0 || (!mine && msg.ReplyToMessage != nil) {
			target = irisAwardTarget(msg, args)
		}
		if (mine && len(args) > 0) || target <= 0 {
			return errors.New("награды [@user|ID] [страница N]; мои награды [страница N]")
		}
		rows, err := db.Query(`SELECT id,degree,description,admin_id,expires_at FROM iris_awards WHERE chat_id=? AND user_id=? AND revoked_at=0 AND (expires_at=0 OR expires_at>?) ORDER BY degree DESC,id DESC LIMIT 5 OFFSET ?`, msg.Chat.ID, target, now.Unix(), (page-1)*5)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := fmt.Sprintf("🏅 <b>Награды ID %d</b> — страница %d", target, page)
		for rows.Next() {
			var id, admin, expires int64
			var degree int
			var description string
			if err := rows.Scan(&id, &degree, &description, &admin, &expires); err != nil {
				return err
			}
			until := "бессрочно"
			if expires > 0 {
				until = time.Unix(expires, 0).In(irisTimezone).Format("02.01.2006 15:04 МСК")
			}
			out += fmt.Sprintf("\n\n#%d · степень %d · от %d · %s\n%s", id, degree, admin, until, html.EscapeString(description))
		}
		if err := rows.Err(); err != nil {
			return err
		}
		sendMsg(bot, msg.Chat.ID, out)
		return nil
	}
	rank := getUserRank(msg.From.ID, msg.Chat.ID, bot)
	maximum, err := irisAwardDegree(msg.Chat.ID, msg.From.ID, rank)
	if err != nil {
		return err
	}
	if key == "awards_give" {
		target, degree, description, expires, err := parseIrisAwardInput(msg, text, now)
		if err != nil {
			return err
		}
		if degree > maximum {
			return fmt.Errorf("вам доступны награды только до %d степени; нужны ранг или назначение награждающим", maximum)
		}
		id, err := createIrisAward(db, msg.Chat.ID, target, msg.From.ID, degree, description, expires, now)
		if err != nil {
			return err
		}
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("🏅 ID %d получил награду #%d степени %d.\n%s", target, id, degree, html.EscapeString(description)))
		return nil
	}
	if key == "awards_manage" {
		degree := 0
		args := parts[1:]
		if strings.HasPrefix(low, "+") {
			if len(args) == 0 {
				return errors.New("+награждающий {максимальная степень 1…8} {@user|ID}, либо ответом")
			}
			degree, err = strconv.Atoi(args[0])
			if err != nil || degree < 1 || degree > irisRankAwardDegree(rank) {
				return errors.New("нельзя назначить степень выше доступной вашему рангу")
			}
			args = args[1:]
		}
		target := irisAwardTarget(msg, args)
		if target <= 0 {
			return errors.New("укажите награждающего")
		}
		if getUserRank(target, msg.Chat.ID, bot) >= rank && target != msg.From.ID && rank < 5 {
			return errors.New("нельзя менять назначение равного/старшего модератора")
		}
		if rank < 1 {
			return errors.New("нужен ранг модератора для изменения назначений")
		}
		var previousDegree int
		var previousAdmin int64
		err := db.QueryRow(`SELECT max_degree,admin_id FROM iris_awarders WHERE chat_id=? AND user_id=?`, msg.Chat.ID, target).Scan(&previousDegree, &previousAdmin)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if rank < 5 && previousAdmin != 0 && previousAdmin != msg.From.ID && (previousDegree > irisRankAwardDegree(rank) || getUserRank(previousAdmin, msg.Chat.ID, bot) >= rank) {
			return errors.New("нельзя менять назначение, защищённое степенью или рангом другого награждающего модератора")
		}
		if err := setIrisAwarder(db, msg.Chat.ID, target, msg.From.ID, degree); err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, "✅ Назначение награждающего обновлено. Снятие назначения не снимает прав, полученных по рангу.")
		return nil
	}
	var where string
	var args []any
	switch {
	case irisStarts(low, "снять все награды"):
		target := irisAwardTarget(msg, parts[3:])
		if target <= 0 {
			return errors.New("укажите получателя наград")
		}
		where, args = "user_id=?", []any{target}
	case irisStarts(low, "снять награды от"):
		target := irisAwardTarget(msg, parts[3:])
		if target <= 0 {
			return errors.New("укажите автора наград")
		}
		where, args = "admin_id=?", []any{target}
	default:
		offset := 2
		if strings.HasPrefix(low, "-награда") {
			offset = 1
		}
		if len(parts) <= offset {
			return errors.New("снять награду {номер} {@user|ID}, либо ответом")
		}
		id, err := strconv.ParseInt(parts[offset], 10, 64)
		if err != nil || id <= 0 {
			return errors.New("некорректный номер награды")
		}
		target := irisAwardTarget(msg, parts[offset+1:])
		if target <= 0 {
			return errors.New("укажите получателя награды")
		}
		where, args = "id=? AND user_id=?", []any{id, target}
	}
	count, err := revokeIrisAwards(db, msg.Chat.ID, msg.From.ID, rank, maximum, where, args, now)
	if err != nil {
		return err
	}
	sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("✅ Снято наград: %d. История выдачи сохранена.", count))
	return nil
}
