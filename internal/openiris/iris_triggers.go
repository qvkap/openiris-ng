package openiris

import (
	"database/sql"
	"encoding/json"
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

var irisTriggerSchema = []string{
	`CREATE TABLE IF NOT EXISTS iris_triggers (chat_id INTEGER NOT NULL,event TEXT NOT NULL,priority INTEGER NOT NULL CHECK(priority BETWEEN 0 AND 5),admin_id INTEGER NOT NULL,actions TEXT NOT NULL,PRIMARY KEY(chat_id,event))`,
	`CREATE TABLE IF NOT EXISTS iris_filters (chat_id INTEGER NOT NULL,event TEXT NOT NULL,enabled INTEGER NOT NULL,param1 INTEGER NOT NULL DEFAULT 0,param2 INTEGER NOT NULL DEFAULT 0,admin_id INTEGER NOT NULL,PRIMARY KEY(chat_id,event))`,
	`CREATE TABLE IF NOT EXISTS iris_filter_allowlist (chat_id INTEGER NOT NULL,kind TEXT NOT NULL,value TEXT NOT NULL,PRIMARY KEY(chat_id,kind,value))`,
	`CREATE TABLE IF NOT EXISTS iris_filter_messages (chat_id INTEGER NOT NULL,user_id INTEGER NOT NULL,message_id INTEGER NOT NULL,sent_at INTEGER NOT NULL,sticker INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(chat_id,message_id))`,
	`CREATE INDEX IF NOT EXISTS iris_filter_messages_user ON iris_filter_messages(chat_id,user_id,sent_at,message_id)`,
	`CREATE INDEX IF NOT EXISTS iris_filter_messages_expiry ON iris_filter_messages(sent_at)`,
	`CREATE TABLE IF NOT EXISTS iris_trigger_runs (chat_id INTEGER NOT NULL,message_id INTEGER NOT NULL,event TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'running',last_error TEXT NOT NULL DEFAULT '',created_at INTEGER NOT NULL,PRIMARY KEY(chat_id,message_id,event))`,
}

type irisTriggerAction struct {
	Command  string
	Duration int64
	Reason   string
}
type irisTrigger struct {
	Event    string
	Priority int
	AdminID  int64
	Actions  []irisTriggerAction
}
type irisFilter struct {
	Event          string
	Param1, Param2 int
	AdminID        int64
}

func irisTriggerEvent(input string) string {
	switch strings.ToLower(strings.Join(strings.Fields(input), " ")) {
	case "русская рулетка", "рулетка":
		return "русская рулетка"
	case "дуэль", "дуэли":
		return "дуэль"
	case "кубы":
		return "кубы"
	case "варнлимит", "лимит варнов":
		return "варнлимит"
	case "маты":
		return "маты"
	case "ссылки":
		return "ссылки"
	case "чаты":
		return "чаты"
	case "сайты":
		return "сайты"
	case "теги":
		return "теги"
	case "стикеры", "гиф":
		return "стикеры"
	case "капс":
		return "капс"
	case "мр", "медленный режим":
		return "мр"
	case "гостевые боты":
		return "гостевые боты"
	case "гс", "голосовые":
		return "гс"
	}
	return ""
}

func isIrisTriggerCommand(text string) bool {
	line, _, _ := strings.Cut(strings.ToLower(text), "\n")
	return irisStarts(line, "+триггер", "-триггер", "триггер", "триггеры", "триги", "+маты", "-маты", "+гс", "-гс", "+чаты", "-чаты", "+сайты", "-сайты", "+теги", "-теги", "+ссылки", "-ссылки", "+стикеры", "-стикеры", "+капс", "-капс", "+медленный режим", "-медленный режим", "+гостевые боты", "-гостевые боты", "+гостевой бот", "-гостевой бот", "+гостьбот", "-гостьбот", "разрешить ссылку", "удалить ссылку")
}

func parseIrisTrigger(text string) (irisTrigger, error) {
	var trigger irisTrigger
	line, body, ok := strings.Cut(text, "\n")
	if !ok {
		return trigger, errors.New("+триггер {событие} [приоритет 0…5] + от 1 до 3 наказаний с новых строк")
	}
	args := strings.Fields(line)[1:]
	if len(args) > 0 {
		if n, err := strconv.Atoi(args[len(args)-1]); err == nil {
			trigger.Priority = n
			args = args[:len(args)-1]
		}
	}
	trigger.Event = irisTriggerEvent(strings.Join(args, " "))
	if trigger.Event == "" || trigger.Priority < 0 || trigger.Priority > 5 {
		return trigger, errors.New("неизвестное событие или приоритет вне 0…5")
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		command, reason, _ := strings.Cut(line, "/")
		parts := strings.Fields(normalizeIrisCommand(strings.TrimSpace(command), ""))
		if len(parts) == 0 {
			return trigger, errors.New("пустая команда триггера")
		}
		action := irisTriggerAction{Command: strings.ToLower(parts[0]), Reason: strings.TrimSpace(reason)}
		switch action.Command {
		case "бан", "мут", "варн", "кик":
		default:
			return trigger, errors.New("в триггере разрешены только бан, мут, варн и кик, без явной цели")
		}
		if trigger.Event == "варнлимит" && action.Command == "варн" {
			return trigger, errors.New("триггер варнлимит не может выдавать варн: это создало бы цикл")
		}
		if len(parts) > 1 {
			duration := parseTime(strings.Join(parts[1:], " "))
			if duration < time.Minute || duration > 365*24*time.Hour || action.Command == "кик" {
				return trigger, errors.New("вместо цели допускается только период от минуты до 365 дней для бана, мута или варна")
			}
			action.Duration = int64(duration)
		}
		if utf16Len(action.Reason) > 500 {
			return trigger, errors.New("причина триггера — до 500 символов")
		}
		trigger.Actions = append(trigger.Actions, action)
	}
	if len(trigger.Actions) < 1 || len(trigger.Actions) > 3 {
		return trigger, errors.New("триггер должен содержать от 1 до 3 наказаний")
	}
	return trigger, nil
}

func loadIrisTrigger(chatID int64, event string) (irisTrigger, error) {
	trigger := irisTrigger{Event: event}
	var actions string
	err := db.QueryRow(`SELECT priority,admin_id,actions FROM iris_triggers WHERE chat_id=? AND event=?`, chatID, event).Scan(&trigger.Priority, &trigger.AdminID, &actions)
	if err == nil {
		err = json.Unmarshal([]byte(actions), &trigger.Actions)
	}
	return trigger, err
}

func loadIrisFilterTrigger(chatID int64, event string, owner int64) (irisTrigger, error) {
	trigger, err := loadIrisTrigger(chatID, event)
	if errors.Is(err, sql.ErrNoRows) && (event == "чаты" || event == "сайты" || event == "теги") {
		trigger, err = loadIrisTrigger(chatID, "ссылки")
	}
	if errors.Is(err, sql.ErrNoRows) {
		command := "варн"
		if event == "гостевые боты" {
			command = "бан"
		}
		return irisTrigger{Event: event, AdminID: owner, Actions: []irisTriggerAction{{Command: command}}}, nil
	}
	return trigger, err
}

func handleIrisTriggerSettings(bot *telego.Bot, msg *telego.Message, text string) error {
	line, body, _ := strings.Cut(text, "\n")
	low := strings.ToLower(line)
	parts := strings.Fields(line)
	if low == "триггер помощь" {
		sendMsgPlain(bot, msg.Chat.ID, "📛 +триггер {событие} [приоритет 0…5]\nМут 10 минут / Причина\n\nДо 3 строк: варн, мут, бан, кик. Фильтры включаются отдельно: -ссылки, -гс, -стикеры [N], -капс [%] [длина], +медленный режим N секунды, -гостевые боты, -маты.\nТриггеры; триггер {событие}; -триггер {событие}.\nПриоритет — максимальный ранг цели, а не повышение прав автора. Права автора перепроверяются. Игровые события начнут работать после реализации соответствующих игр.")
		return nil
	}
	if irisStarts(low, "+триггер") {
		trigger, err := parseIrisTrigger(text)
		if err != nil {
			return err
		}
		if trigger.Priority > getUserRank(msg.From.ID, msg.Chat.ID, bot) {
			return errors.New("приоритет не может превышать ваш текущий ранг")
		}
		for _, action := range trigger.Actions {
			if !canUserAccessCommand(msg.Chat.ID, msg.From.ID, irisTriggerCommandKey(action.Command), bot) {
				return errors.New("у вас нет доступа к одному из наказаний триггера")
			}
		}
		actions, err := json.Marshal(trigger.Actions)
		if err != nil {
			return err
		}
		_, err = db.Exec(`INSERT INTO iris_triggers VALUES (?,?,?,?,?) ON CONFLICT(chat_id,event) DO UPDATE SET priority=excluded.priority,admin_id=excluded.admin_id,actions=excluded.actions`, msg.Chat.ID, trigger.Event, trigger.Priority, msg.From.ID, string(actions))
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ Триггер сохранён. Для событий сообщений включите соответствующий фильтр отдельно.")
		}
		return err
	}
	if irisStarts(low, "-триггер", "триггер") {
		event := irisTriggerEvent(strings.Join(parts[1:], " "))
		if event == "" {
			return errors.New("неизвестное событие триггера")
		}
		if strings.HasPrefix(low, "-") {
			result, err := db.Exec(`DELETE FROM iris_triggers WHERE chat_id=? AND event=?`, msg.Chat.ID, event)
			if err := irisRequireAffected(result, err); err != nil {
				return err
			}
			sendMsgPlain(bot, msg.Chat.ID, "✅ Триггер удалён; включённый фильтр снова использует стандартное наказание.")
			return nil
		}
		trigger, err := loadIrisTrigger(msg.Chat.ID, event)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("свой триггер не установлен; фильтр использует стандартное наказание")
		}
		if err != nil {
			return err
		}
		out := fmt.Sprintf("📛 %s · приоритет %d · автор %d", event, trigger.Priority, trigger.AdminID)
		for _, action := range trigger.Actions {
			out += fmt.Sprintf("\n%s %s / %s", action.Command, time.Duration(action.Duration), html.EscapeString(action.Reason))
		}
		sendMsg(bot, msg.Chat.ID, out)
		return nil
	}
	if low == "триггеры" || low == "триги" {
		rows, err := db.Query(`SELECT event,priority,admin_id FROM iris_triggers WHERE chat_id=? ORDER BY event`, msg.Chat.ID)
		if err != nil {
			return err
		}
		out := "📛 <b>Триггеры</b>"
		for rows.Next() {
			var event string
			var priority int
			var admin int64
			if err := rows.Scan(&event, &priority, &admin); err != nil {
				rows.Close()
				return err
			}
			out += fmt.Sprintf("\n%s · %d · автор %d", event, priority, admin)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		rows, err = db.Query(`SELECT event,enabled,param1,param2 FROM iris_filters WHERE chat_id=? ORDER BY event`, msg.Chat.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		out += "\n\n<b>Фильтры (по умолчанию выключены)</b>"
		for rows.Next() {
			var event string
			var enabled bool
			var p1, p2 int
			if err := rows.Scan(&event, &enabled, &p1, &p2); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%s: %t (%d, %d)", event, enabled, p1, p2)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		sendMsg(bot, msg.Chat.ID, out)
		return nil
	}
	if irisStarts(low, "разрешить ссылку", "удалить ссылку") {
		if len(parts) != 3 || strings.TrimSpace(body) != "" {
			return errors.New("разрешить ссылку {полный URL}; удалить ссылку {полный URL}")
		}
		value := normalizeIrisFilterURL(parts[2])
		if value == "" {
			return errors.New("нужна корректная ссылка http(s) или t.me, не шаблон")
		}
		var err error
		if strings.HasPrefix(low, "разрешить") {
			_, err = db.Exec(`INSERT OR IGNORE INTO iris_filter_allowlist VALUES (?,'url',?)`, msg.Chat.ID, value)
		} else {
			_, err = db.Exec(`DELETE FROM iris_filter_allowlist WHERE chat_id=? AND kind='url' AND value=?`, msg.Chat.ID, value)
		}
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ Список разрешённых точных ссылок обновлён.")
		}
		return err
	}
	if irisStarts(low, "+гостевой бот", "-гостевой бот", "+гостьбот", "-гостьбот") {
		offset := 2
		if strings.Contains(strings.ToLower(parts[0]), "гостьбот") {
			offset = 1
		}
		if len(parts) != offset+1 {
			return errors.New("+гостевой бот @username; -гостевой бот @username")
		}
		username := strings.ToLower(telegramUserReference(parts[offset]))
		if !irisBotUsername.MatchString(username) {
			return errors.New("укажите username гостевого бота")
		}
		var err error
		if strings.HasPrefix(low, "+") {
			_, err = db.Exec(`INSERT OR IGNORE INTO iris_filter_allowlist VALUES (?,'bot',?)`, msg.Chat.ID, username)
		} else {
			_, err = db.Exec(`DELETE FROM iris_filter_allowlist WHERE chat_id=? AND kind='bot' AND value=?`, msg.Chat.ID, username)
		}
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ Исключения гостевых ботов обновлены.")
		}
		return err
	}
	event := ""
	args := []string{}
	for words := min(3, len(parts)); words >= 1; words-- {
		candidate := strings.Join(parts[:words], " ")
		candidate = strings.TrimLeft(candidate, "+-")
		if event = irisTriggerEvent(candidate); event != "" {
			args = parts[words:]
			break
		}
	}
	if event == "" {
		return errors.New("неизвестный фильтр")
	}
	enabled := strings.HasPrefix(low, "-")
	if event == "мр" {
		enabled = !enabled
	}
	p1, p2 := 0, 0
	switch event {
	case "капс":
		p1, p2 = 80, 5
		if len(args) > 2 {
			return errors.New("-капс [процент 1…100] [число букв 1…4000]")
		}
		if len(args) > 0 {
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > 100 {
				return errors.New("процент капса: 1…100")
			}
			p1 = n
		}
		if len(args) > 1 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 || n > 4000 {
				return errors.New("длина для капса: 1…4000 букв")
			}
			p2 = n
		}
	case "стикеры":
		p1 = 1
		if len(args) > 1 {
			return errors.New("-стикеры [1…100]")
		}
		if len(args) == 1 {
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > 100 {
				return errors.New("порог стикеров: 1…100")
			}
			p1 = n
		}
	case "мр":
		if enabled {
			if len(args) != 2 {
				return errors.New("+медленный режим {1…100 сообщений} {1…3600 секунд}")
			}
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > 100 {
				return errors.New("число сообщений: 1…100")
			}
			p1 = n
			n, err = strconv.Atoi(args[1])
			if err != nil || n < 1 || n > 3600 {
				return errors.New("период: 1…3600 секунд")
			}
			p2 = n
		} else if len(args) > 0 {
			return errors.New("-медленный режим без параметров")
		}
	default:
		if len(args) > 0 {
			return errors.New("у этого фильтра нет числовых параметров")
		}
	}
	events := []string{event}
	if event == "ссылки" {
		events = []string{"чаты", "сайты", "теги"}
	}
	if enabled {
		for _, event := range events {
			trigger, err := loadIrisFilterTrigger(msg.Chat.ID, event, msg.From.ID)
			if err != nil {
				return err
			}
			for _, action := range trigger.Actions {
				if !canUserAccessCommand(msg.Chat.ID, trigger.AdminID, irisTriggerCommandKey(action.Command), bot) {
					return errors.New("у автора исхода фильтра нет доступа к его наказанию; настройте ДК или установите другой триггер")
				}
			}
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, event := range events {
		if _, err := tx.Exec(`INSERT INTO iris_filters VALUES (?,?,?,?,?,?) ON CONFLICT(chat_id,event) DO UPDATE SET enabled=excluded.enabled,param1=excluded.param1,param2=excluded.param2,admin_id=excluded.admin_id`, msg.Chat.ID, event, enabled, p1, p2, msg.From.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("✅ Фильтр «%s»: %t. Модераторы выше приоритета и администраторы Telegram защищены.", event, enabled))
	return nil
}

func irisTriggerCommandKey(command string) string {
	switch command {
	case "бан":
		return "ban"
	case "мут":
		return "mute"
	case "варн":
		return "warn"
	case "кик":
		return "kick"
	}
	return ""
}

func isIrisTriggerAuthorActive(bot *telego.Bot, chatID, userID int64) bool {
	if !canUserAccessCommand(chatID, userID, "safety_manage", bot) {
		return false
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(chatID), UserID: userID})
	return err == nil && member != nil && member.MemberUser().ID == userID && (member.MemberStatus() == telego.MemberStatusMember || member.MemberStatus() == telego.MemberStatusAdministrator || member.MemberStatus() == telego.MemberStatusCreator)
}

func validateIrisTriggerAuthority(bot *telego.Bot, chatID int64, trigger irisTrigger, target *targetUser) error {
	if trigger.AdminID <= 0 || target == nil || target.id <= 0 || target.id == trigger.AdminID || target.id == vipAdminID || (meUser != nil && target.id == meUser.ID) {
		return errors.New("защищённая или неизвестная цель")
	}
	if len(trigger.Actions) == 0 || len(trigger.Actions) > 3 || trigger.Priority < 0 || trigger.Priority > 5 {
		return errors.New("некорректная конфигурация триггера")
	}
	if !isIrisTriggerAuthorActive(bot, chatID, trigger.AdminID) {
		return errors.New("автор потерял права или больше не подтверждён как действующий участник чата")
	}
	rank := getUserRank(trigger.AdminID, chatID, bot)
	targetRank := getUserRank(target.id, chatID, bot)
	if trigger.Priority > rank || targetRank > trigger.Priority || (targetRank >= rank && rank < 5) {
		return errors.New("приоритет или текущая иерархия рангов не разрешают наказание")
	}
	member, err := bot.GetChatMember(&telego.GetChatMemberParams{ChatID: tu.ID(chatID), UserID: target.id})
	if err != nil || member == nil || member.MemberUser().ID != target.id {
		return errors.New("не удалось проверить права цели в Telegram")
	}
	if member.MemberStatus() == telego.MemberStatusCreator || member.MemberStatus() == telego.MemberStatusAdministrator {
		return errors.New("администраторы Telegram защищены от фильтров")
	}
	for _, action := range trigger.Actions {
		key := irisTriggerCommandKey(action.Command)
		if key == "" || action.Duration < 0 || action.Duration > int64(365*24*time.Hour) || (action.Duration > 0 && (action.Duration < int64(time.Minute) || key == "kick")) || (trigger.Event == "варнлимит" && key == "warn") || !canUserAccessCommand(chatID, trigger.AdminID, key, bot) {
			return errors.New("у автора больше нет доступа к наказанию")
		}
	}
	return nil
}

func executeIrisTrigger(bot *telego.Bot, msg *telego.Message, target *targetUser, trigger irisTrigger) (string, bool) {
	if err := validateIrisTriggerAuthority(bot, msg.Chat.ID, trigger, target); err != nil {
		return "📛 Триггер не выполнен: " + html.EscapeString(err.Error()), false
	}
	actor := *msg
	actor.From = &telego.User{ID: trigger.AdminID}
	out := ""
	allOK := true
	for _, action := range trigger.Actions {
		reason := action.Reason
		if reason == "" {
			reason = "Автоматический триггер: " + trigger.Event
		}
		duration := time.Duration(action.Duration)
		var result string
		ok := false
		switch action.Command {
		case "бан", "мут":
			key := irisTriggerCommandKey(action.Command)
			if !canOverrideIrisPunishment(bot, &actor, target, key) {
				allOK = false
				continue
			}
			if duration == 0 && action.Command == "мут" {
				duration = getIrisDefaultDuration(msg.Chat.ID, "mute", 7*24*time.Hour)
			}
			if duration == 0 && action.Command == "бан" {
				duration = getIrisDefaultDuration(msg.Chat.ID, "ban", 0)
			}
			result, ok = applyPunishment(bot, &actor, target, key, duration, reason)
		case "кик":
			if !canOverrideIrisPunishment(bot, &actor, target, moderationActionBan) {
				allOK = false
				continue
			}
			if err := applyBanNow(bot, msg.Chat.ID, target.id, nil); err == nil {
				if err = bot.UnbanChatMember(&telego.UnbanChatMemberParams{ChatID: tu.ID(msg.Chat.ID), UserID: target.id}); err == nil {
					recordModerationEvent(msg.Chat.ID, target, moderationActionKick, moderationStatusCompleted, reason, trigger.AdminID, nil)
					result, ok = "👟 Пользователь кикнут автоматическим триггером.", true
				} else {
					result = "❌ Удаление выполнено, но разбан для завершения кика не удался."
				}
			} else {
				result = "❌ Не удалось кикнуть пользователя по триггеру."
			}
		case "варн":
			if trigger.Event == "варнлимит" {
				result = "❌ Циклический триггер варнлимит запрещён."
			} else {
				result, ok = issueIrisWarning(bot, &actor, target, duration, reason)
			}
		}
		if !ok {
			allOK = false
		}
		if result != "" {
			out += "\n" + result
		}
	}
	return strings.TrimSpace(out), allOK
}

func runIrisWarnLimit(bot *telego.Bot, msg *telego.Message, target *targetUser) (string, bool, bool) {
	trigger, err := loadIrisTrigger(msg.Chat.ID, "варнлимит")
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false
	}
	if err != nil {
		return "❌ Не удалось прочитать триггер варнлимит.", false, true
	}
	out, ok := executeIrisTrigger(bot, msg, target, trigger)
	return out, ok, true
}

func processIrisMessageFilters(bot *telego.Bot, msg *telego.Message) bool {
	if msg.From == nil || msg.From.IsBot || msg.MessageID <= 0 {
		return false
	}
	username := ""
	if meUser != nil {
		username = meUser.Username
	}
	normalized := normalizeIrisCommand(msg.Text, username)
	if isIrisTriggerCommand(normalized) && canUserAccessCommand(msg.Chat.ID, msg.From.ID, "safety_manage", bot) {
		return false
	}
	filters, err := loadIrisMessageFilters(msg.Chat.ID)
	if err != nil {
		log.Printf("filters load: %v", err)
		return false
	}
	if len(filters) == 0 {
		return false
	}
	event, owner, err := detectIrisFilterEvent(msg, filters, time.Now())
	if err != nil {
		log.Printf("filter evaluation: %v", err)
		return false
	}
	if event == "" {
		return false
	}
	trigger, err := loadIrisFilterTrigger(msg.Chat.ID, event, owner)
	if err != nil {
		log.Printf("trigger load: %v", err)
		return false
	}
	target := &targetUser{id: msg.From.ID, uname: normalizeUsername(msg.From.Username), displayName: msg.From.FirstName, html: getMention(msg.From.ID, msg.From.FirstName), inChat: true}
	if err := validateIrisTriggerAuthority(bot, msg.Chat.ID, trigger, target); err != nil {
		return false
	}
	// The filter enabler must also retain management rights, even if a separate
	// trigger author still has privileges.
	if owner != trigger.AdminID && !isIrisTriggerAuthorActive(bot, msg.Chat.ID, owner) {
		return false
	}
	result, err := db.Exec(`INSERT OR IGNORE INTO iris_trigger_runs(chat_id,message_id,event,created_at) VALUES (?,?,?,?)`, msg.Chat.ID, msg.MessageID, event, time.Now().Unix())
	if err != nil {
		log.Printf("trigger claim: %v", err)
		return true
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return true
	}
	var deletionError error
	if canUserAccessCommand(msg.Chat.ID, trigger.AdminID, "delete_message", bot) {
		deletionError = bot.DeleteMessage(&telego.DeleteMessageParams{ChatID: tu.ID(msg.Chat.ID), MessageID: msg.MessageID})
	}
	out, ok := executeIrisTrigger(bot, msg, target, trigger)
	status, lastError := "done", ""
	if !ok {
		status, lastError = "failed", "one or more actions failed"
	}
	if deletionError != nil {
		status, lastError = "failed", "message deletion failed"
		out += "\n❌ Telegram не подтвердил удаление сообщения."
	}
	if _, err := db.Exec(`UPDATE iris_trigger_runs SET status=?,last_error=? WHERE chat_id=? AND message_id=? AND event=?`, status, lastError, msg.Chat.ID, msg.MessageID, event); err != nil {
		log.Printf("trigger finish: %v", err)
	}
	if out != "" {
		sendMsg(bot, msg.Chat.ID, out)
	}
	return true
}
