package openiris

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/mymmrac/telego"
)

func registerIrisCommands() {
	modulesCatalog = append(modulesCatalog,
		moduleMeta{Key: "notes", Title: "Заметки", Description: "Хранение текстов чата"},
		moduleMeta{Key: "bookmarks", Title: "Закладки", Description: "Чатбук и личные закладки"},
		moduleMeta{Key: "timers", Title: "Таймеры", Description: "Отложенные сообщения и команды"},
		moduleMeta{Key: "reports", Title: "Репорты", Description: "Жалобы участников"},
		moduleMeta{Key: "safety", Title: "Антиспам", Description: "Локальные антиспам и SCAM-базы"},
		moduleMeta{Key: "market", Title: "Локальная биржа", Description: "Виртуальные монеты и голд OpenIris"},
		moduleMeta{Key: "awards", Title: "Награды", Description: "Медали и награждающие"},
		moduleMeta{Key: "quotes", Title: "Цитаты", Description: "Локальные стикеры и PNG из сообщений"},
		moduleMeta{Key: "votes", Title: "Голосования", Description: "Голосования за команды и бан"},
	)
	commandsCatalog = append(commandsCatalog,
		commandMeta{Key: "notes_manage", Module: "notes", Title: "управление заметками", DefaultRank: 3},
		commandMeta{Key: "notes_view", Module: "notes", Title: "вызвать заметку", DefaultRank: 0},
		commandMeta{Key: "notes_list", Module: "notes", Title: "вызов списка заметок", DefaultRank: 0},
		commandMeta{Key: "bookmark_add", Module: "bookmarks", Title: "добавить закладку", DefaultRank: 0},
		commandMeta{Key: "bookmark_view", Module: "bookmarks", Title: "вызвать закладку", DefaultRank: 0},
		commandMeta{Key: "bookmark_list", Module: "bookmarks", Title: "чатбук", DefaultRank: 0},
		commandMeta{Key: "bookmark_moderate", Module: "bookmarks", Title: "модерация закладок", DefaultRank: 1},
		commandMeta{Key: "timer", Module: "timers", Title: "таймер", DefaultRank: 0},
		commandMeta{Key: "report", Module: "reports", Title: "репорт", DefaultRank: 0},
		commandMeta{Key: "reports_manage", Module: "reports", Title: "управление репортами", DefaultRank: 1},
		commandMeta{Key: "roles_manage", Module: "moderation", Title: "повысить", DefaultRank: 4},
		commandMeta{Key: "roles_log", Module: "moderation", Title: "модер лог", DefaultRank: 1},
		commandMeta{Key: "warns_view", Module: "moderation", Title: "предупреждения пользователя", DefaultRank: 0},
		commandMeta{Key: "punishment_info", Module: "moderation", Title: "проверить мут", DefaultRank: 1},
		commandMeta{Key: "access_manage", Module: "panel", Title: "управление доступом команд", DefaultRank: 5},
		commandMeta{Key: "access_view", Module: "panel", Title: "вызов дк", DefaultRank: 0},
		commandMeta{Key: "safety_manage", Module: "safety", Title: "унб", DefaultRank: 4},
		commandMeta{Key: "safety_view", Module: "safety", Title: "проверить спам", DefaultRank: 0},
		commandMeta{Key: "wallet", Module: "market", Title: "мешок", DefaultRank: 0},
		commandMeta{Key: "transfers", Module: "market", Title: "передать", DefaultRank: 0},
		commandMeta{Key: "checks", Module: "market", Title: "чеки", DefaultRank: 0},
		commandMeta{Key: "exchange", Module: "market", Title: "биржа", DefaultRank: 0},
		commandMeta{Key: "gold_issue", Module: "market", Title: "биржа выпуск", DefaultRank: 5},
		commandMeta{Key: "awards_give", Module: "awards", Title: "наградить", DefaultRank: 0},
		commandMeta{Key: "awards_view", Module: "awards", Title: "вызов наград", DefaultRank: 0},
		commandMeta{Key: "awards_remove", Module: "awards", Title: "снятие наград", DefaultRank: 0},
		commandMeta{Key: "awards_manage", Module: "awards", Title: "управление наградами", DefaultRank: 4},
		commandMeta{Key: "quote", Module: "quotes", Title: "цитата", DefaultRank: 0},
		commandMeta{Key: "quote_color", Module: "quotes", Title: "цвет цитат", DefaultRank: 0},
		commandMeta{Key: "themes", Module: "moderation", Title: "темы", DefaultRank: 5},
		commandMeta{Key: "themes_view", Module: "moderation", Title: "просмотр тем", DefaultRank: 0},
		commandMeta{Key: "vote_start", Module: "votes", Title: "гк начать", DefaultRank: 1},
		commandMeta{Key: "ban_vote_start", Module: "votes", Title: "гб начать", DefaultRank: 1},
		commandMeta{Key: "vote_view", Module: "votes", Title: "гб список", DefaultRank: 0},
		commandMeta{Key: "vote_cast", Module: "votes", Title: "участие в голосовании", DefaultRank: 0},
		commandMeta{Key: "vote_cancel", Module: "votes", Title: "отмена голосования", DefaultRank: 0},
		commandMeta{Key: "ai_chat", Module: "profile", Title: "ии", DefaultRank: 0},
	)
}

func initIrisSchema(database *sql.DB) error {
	queries := []string{
		`CREATE TABLE IF NOT EXISTS iris_notes (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, name TEXT NOT NULL, name_key TEXT NOT NULL, body TEXT NOT NULL, author_id INTEGER NOT NULL, UNIQUE(chat_id, name_key))`,
		`CREATE TABLE IF NOT EXISTS iris_bookmarks (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, message_id INTEGER NOT NULL, title TEXT NOT NULL, hidden INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS iris_bookmarks_chat ON iris_bookmarks(chat_id, user_id, hidden)`,
		`CREATE TABLE IF NOT EXISTS iris_bookmark_blocks (chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, PRIMARY KEY(chat_id, user_id))`,
		`CREATE TABLE IF NOT EXISTS iris_timers (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, due_at INTEGER NOT NULL, payload TEXT NOT NULL, context TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending', last_error TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS iris_timers_due ON iris_timers(status, due_at)`,
		`CREATE TABLE IF NOT EXISTS iris_reports (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, reporter_id INTEGER NOT NULL, target_id INTEGER NOT NULL, message_id INTEGER NOT NULL, reason TEXT NOT NULL, created_at INTEGER NOT NULL, status TEXT NOT NULL DEFAULT 'open', UNIQUE(chat_id, reporter_id, message_id))`,
		`CREATE TABLE IF NOT EXISTS iris_role_log (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, user_id INTEGER NOT NULL, admin_id INTEGER NOT NULL, old_rank INTEGER NOT NULL, new_rank INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS iris_access_log (id INTEGER PRIMARY KEY AUTOINCREMENT, chat_id INTEGER NOT NULL, admin_id INTEGER NOT NULL, command_key TEXT NOT NULL, enabled INTEGER NOT NULL, min_rank INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS iris_defaults (chat_id INTEGER NOT NULL, setting TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY(chat_id, setting))`,
	}
	queries = append(queries, irisSafetySchema...)
	queries = append(queries, irisEconomySchema...)
	queries = append(queries, irisAwardsSchema...)
	queries = append(queries, irisCleanupSchema...)
	queries = append(queries, irisTriggerSchema...)
	queries = append(queries, quoteSchema...)
	queries = append(queries, irisVotesSchema...)
	tx, err := database.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range queries {
		if _, err := tx.Exec(query); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func irisExtensionKey(text string) string {
	line, _, _ := strings.Cut(strings.ToLower(text), "\n")
	line = strings.TrimSpace(line)
	switch {
	case irisVoteCommandKey(text) != "":
		return irisVoteCommandKey(text)
	case irisThemeCommandKey(text) != "":
		return irisThemeCommandKey(text)
	case irisStarts(line, "q", "цитата"):
		return "quote"
	case irisStarts(line, "qcolor"):
		return "quote_color"
	case irisStarts(line, "privacy", "hidden"):
		return "quote_privacy"
	case isIrisTriggerCommand(text):
		return "safety_manage"
	case irisStarts(line, "наградить"):
		return "awards_give"
	case irisStarts(line, "награды", "мои награды", "кто награждающий"):
		return "awards_view"
	case irisStarts(line, "снять все награды", "снять награды от", "снять награду", "-награда"):
		return "awards_remove"
	case irisStarts(line, "+награждающий", "-награждающий"):
		return "awards_manage"
	case irisStarts(line, "-смс", "пург"):
		return "delete_message"
	case irisStarts(line, "+ирис антиспам", "-ирис антиспам", "+ирис спам", "-ирис спам", "+спам", "-спам", "+скам", "-скам", "+scam", "-scam"):
		return "safety_manage"
	case irisStarts(line, "проверить спам", "проверить скам", "антиспам", "скамлист", "спамлист", "лог безопасности"):
		return "safety_view"
	case line == "мешок" || line == "баланс" || irisStarts(line, "где мои ириски", "история ирисок", "путешествие ирисок", "куда пропали мои ириски"):
		return "wallet"
	case irisStarts(line, "передать", "разрешить переводы", "запретить переводы"):
		return "transfers"
	case irisStarts(line, "создать чек", "+чек", "+именной чек", "мои чеки", "чек", "отменить чек", "удалить чек", "-чек", "активировать чек"):
		return "checks"
	case irisStarts(line, "биржа выпуск"):
		return "gold_issue"
	case irisStarts(line, "биржа"):
		return "exchange"
	case irisStarts(line, "мут период", "бан период", "варны лимит", "варны чс", "варны период"):
		return "chat_settings"
	case irisStarts(line, "+заметка", "-заметка", "~заметка", "~название заметки", "текст заметки"):
		return "notes_manage"
	case irisStarts(line, "заметка"):
		return "notes_view"
	case irisStarts(line, "заметки"):
		return "notes_list"
	case irisStarts(line, "+закладка"):
		return "bookmark_add"
	case irisStarts(line, "закладка"):
		return "bookmark_view"
	case irisStarts(line, "чатбук", "мои закладки", "закладки"):
		return "bookmark_list"
	case irisStarts(line, "-закладка", "исключить закладку", "+кладмен", "-кладмен"):
		return "bookmark_moderate"
	case irisStarts(line, "таймер", "таймеры", "-таймер", "сбросить таймеры"):
		return "timer"
	case line == "репорт":
		return "report"
	case irisStarts(line, "репортлист", "сброс репортов", "закрыть репорт"):
		return "reports_manage"
	case irisStarts(line, "+модер", "повысить", "понизить", "восстановить создателя") || (irisStarts(line, "снять") && !irisStarts(line, "снять варн", "снять все варны", "снять всех")):
		return "roles_manage"
	case irisStarts(line, "модер лог", "мой модер лог", "твой модер лог", "кто назначил", "роль"):
		return "roles_log"
	case irisStarts(line, "варны", "мои варны") && !irisStarts(line, "варны лимит", "варны чс", "варны период"):
		return "warns_view"
	case irisStarts(line, "причина", "проверить мут"):
		return "punishment_info"
	case irisStarts(line, "дк", "+дк", "-дк", "мой дк", "сброс команд", "лог дк"):
		return "access_view"
	}
	return ""
}

func irisStarts(line string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if line == prefix || strings.HasPrefix(line, prefix+" ") {
			return true
		}
	}
	return false
}

func handleIrisExtension(bot *telego.Bot, msg *telego.Message, text string) bool {
	key := irisExtensionKey(text)
	if key == "" {
		return false
	}
	// Bookmark authors may remove/hide their own entries without moderator rights.
	ownerAction := key == "bookmark_moderate" && irisStarts(strings.ToLower(text), "-закладка", "исключить закладку")
	if ownerAction {
		if enabled, _ := getCommandSetting(msg.Chat.ID, key); !enabled {
			canUseCommand(bot, msg, key)
			return true
		}
	}
	// Only the actual Telegram owner can use the recovery command.
	recovery := strings.EqualFold(text, "восстановить создателя")
	// Personal anonymization remains available even if quotes are disabled.
	if !ownerAction && !recovery && key != "quote_privacy" && !canUseCommand(bot, msg, key) {
		return true
	}
	var err error
	switch key {
	case "vote_start", "ban_vote_start", "vote_view", "vote_cast", "vote_cancel":
		err = handleIrisVotes(bot, msg, text, key)
	case "themes", "themes_view":
		err = handleIrisThemes(bot, msg, text)
	case "quote", "quote_color", "quote_privacy":
		err = handleQuote(bot, msg, text, key)
	case "awards_give", "awards_view", "awards_remove", "awards_manage":
		err = handleIrisAwards(bot, msg, text, key)
	case "delete_message":
		err = handleIrisCleanup(bot, msg, text)
	case "safety_manage", "safety_view":
		if isIrisTriggerCommand(text) {
			err = handleIrisTriggerSettings(bot, msg, text)
		} else {
			err = handleIrisSafety(bot, msg, text, key)
		}
	case "wallet", "transfers", "checks":
		err = handleIrisEconomy(bot, msg, text, key)
	case "exchange", "gold_issue":
		err = handleIrisExchange(bot, msg, text, key)
	case "chat_settings":
		err = handleIrisModerationDefaults(bot, msg, text)
	case "notes_manage", "notes_view", "notes_list":
		err = handleIrisNotes(bot, msg, text, key)
	case "bookmark_add", "bookmark_view", "bookmark_list", "bookmark_moderate":
		err = handleIrisBookmarks(bot, msg, text, key)
	case "timer":
		err = handleIrisTimers(bot, msg, text)
	case "report", "reports_manage":
		err = handleIrisReports(bot, msg, text, key)
	case "roles_manage", "roles_log":
		err = handleIrisRoles(bot, msg, text, key)
	case "access_view":
		err = handleIrisAccess(bot, msg, text)
	case "warns_view", "punishment_info":
		err = handleIrisPunishmentInfo(bot, msg, text, key)
	}
	if err != nil {
		if key == "quote" || key == "quote_color" || key == "quote_privacy" {
			sendQuoteText(bot, msg, "❌ | "+err.Error())
		} else {
			sendMsgPlain(bot, msg.Chat.ID, "❌ | "+err.Error())
		}
	}
	return true
}

func irisRequireAffected(result sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("ошибка сохранения: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("запись не найдена")
	}
	return nil
}
