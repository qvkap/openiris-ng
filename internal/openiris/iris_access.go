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

func resolveIrisCommandSetting(name string) (commandMeta, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	aliases := map[string]string{
		"выдача варнов": "warn", "снятие варнов": "remove_warn", "выдача мута": "mute",
		"список мутов": "mutelist", "вызов админов": "summon_mods", "выдача бана": "ban",
		"таймеры": "timer", "заметки": "notes_manage", "репорты": "reports_manage",
		"управление триггерами": "safety_manage", "триггеры": "safety_manage",
	}
	if alias, ok := aliases[name]; ok {
		name = alias
	}
	if meta, ok := commandCatalogByKey[name]; ok {
		return meta, true
	}
	for _, meta := range commandsCatalog {
		if strings.ToLower(meta.Title) == name {
			return meta, true
		}
	}
	if n, err := strconv.Atoi(name); err == nil && n > 0 && n <= len(commandsCatalog) {
		return commandsCatalog[n-1], true
	}
	return commandMeta{}, false
}

func handleIrisAccess(bot *telego.Bot, msg *telego.Message, text string) error {
	low := strings.ToLower(text)
	if low == "дк" || irisStarts(low, "мой дк") || irisStarts(low, "дк") && len(strings.Fields(text)) == 2 {
		parts := strings.Fields(text)
		page := parsePage(parts, 1)
		personal := irisStarts(low, "мой дк")
		if personal {
			page = parsePage(parts, 2)
		}
		page, pages, offset := getPageBounds(len(commandsCatalog), page, 10)
		out := "🎛 <b>Доступ команд OpenIris</b>\n"
		for i := offset; i < min(offset+10, len(commandsCatalog)); i++ {
			meta := commandsCatalog[i]
			enabled, rank := getCommandSetting(msg.Chat.ID, meta.Key)
			if personal {
				enabled = canUserAccessCommand(msg.Chat.ID, msg.From.ID, meta.Key, bot)
			}
			state := "✅"
			if !enabled {
				state = "❌"
			}
			out += fmt.Sprintf("\n%s %d. %s [%s] — ранг %d", state, i+1, html.EscapeString(meta.Title), meta.Key, rank)
		}
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("%s\n\nСтраница %d/%d\nНомера локальные для OpenIris; используйте ключи или названия.", out, page, pages))
		return nil
	}
	if irisStarts(low, "лог дк") {
		where := "chat_id = ?"
		args := []any{msg.Chat.ID}
		ref := strings.TrimSpace(text[len("лог дк"):])
		if ref != "" {
			meta, ok := resolveIrisCommandSetting(ref)
			if !ok {
				return errors.New("команда не найдена")
			}
			where += " AND command_key = ?"
			args = append(args, meta.Key)
		}
		rows, err := db.Query(`SELECT command_key, enabled, min_rank, admin_id, created_at FROM iris_access_log WHERE `+where+` ORDER BY id DESC LIMIT 20`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "🎛 <b>Лог доступа команд</b>\n"
		for rows.Next() {
			var key string
			var enabled bool
			var rank int
			var actor, timestamp int64
			if err := rows.Scan(&key, &enabled, &rank, &actor, &timestamp); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%s %s: включена=%t, ранг=%d, ID=%d", time.Unix(timestamp, 0).Format("02.01 15:04"), html.EscapeString(key), enabled, rank, actor)
		}
		sendMsg(bot, msg.Chat.ID, out)
		return rows.Err()
	}
	if !canUseCommand(bot, msg, "access_manage") {
		return nil
	}
	// Do not allow configuration to turn the access-management control into a public command.
	if getUserRank(msg.From.ID, msg.Chat.ID, bot) != 5 {
		return errors.New("изменять доступ команд может только создатель (5 ранг)")
	}
	if low == "сброс команд" {
		if err := updateConfig(func(cfg *appConfig) { cfg.CommandSettings = defaultCommandSettings() }); err != nil {
			return err
		}
		_, err := db.Exec(`INSERT INTO iris_access_log(chat_id, admin_id, command_key, enabled, min_rank, created_at) VALUES (?, ?, '*reset*', 1, 0, ?)`, msg.Chat.ID, msg.From.ID, time.Now().Unix())
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, "✅ | Доступ команд сброшен.")
		}
		return err
	}
	parts := strings.Fields(text)
	if len(parts) < 2 {
		return errors.New("формат: дк {команда} {0–6}, +дк {команда}, -дк {команда}")
	}
	rank := 0
	enabled := !strings.HasPrefix(low, "-дк")
	nameParts := parts[1:]
	if strings.EqualFold(parts[0], "дк") {
		var err error
		rank, err = strconv.Atoi(parts[len(parts)-1])
		if err != nil || rank < 0 || rank > 6 {
			return errors.New("ранг должен быть от 0 до 6 (6 — отключить)")
		}
		enabled = rank != 6
		nameParts = parts[1 : len(parts)-1]
		if rank == 6 {
			rank = 0
		}
	}
	meta, ok := resolveIrisCommandSetting(strings.Join(nameParts, " "))
	if !ok {
		return errors.New("команда не найдена; названия и номера доступны через «дк»")
	}
	if meta.Key == "access_manage" {
		return errors.New("нельзя менять доступ к управлению правами через эту команду")
	}
	if err := updateConfig(func(cfg *appConfig) {
		cfg.CommandSettings[meta.Key] = commandSettingConfig{Enabled: enabled, MinRank: rank}
	}); err != nil {
		return err
	}
	if _, err := db.Exec(`INSERT INTO iris_access_log(chat_id, admin_id, command_key, enabled, min_rank, created_at) VALUES (?, ?, ?, ?, ?, ?)`, msg.Chat.ID, msg.From.ID, meta.Key, enabled, rank, time.Now().Unix()); err != nil {
		return err
	}
	sendMsgPlain(bot, msg.Chat.ID, "✅ | Доступ команды обновлён.")
	return nil
}
