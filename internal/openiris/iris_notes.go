package openiris

import (
	"database/sql"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mymmrac/telego"
)

type irisNote struct {
	ID   int64
	Name string
	Body string
}

func validateIrisNoteName(name string) error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 40 {
		return errors.New("название должно содержать от 1 до 40 символов")
	}
	return nil
}

func createIrisNote(database *sql.DB, chatID, authorID int64, name, body string) (int64, error) {
	name = strings.TrimSpace(name)
	if err := validateIrisNoteName(name); err != nil {
		return 0, err
	}
	if body == "" || utf16Len(body) > 4000 {
		return 0, errors.New("текст заметки должен содержать от 1 до 4000 символов с учётом разметки")
	}
	// The limit and insertion are a single statement, including concurrent requests.
	result, err := database.Exec(`INSERT INTO iris_notes(chat_id, name, name_key, body, author_id)
		SELECT ?, ?, ?, ?, ? WHERE (SELECT COUNT(*) FROM iris_notes WHERE chat_id = ?) < 100`,
		chatID, name, strings.ToLower(name), body, authorID, chatID)
	if err != nil {
		return 0, fmt.Errorf("не удалось создать заметку; проверьте уникальность названия: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return 0, errors.New("достигнут лимит: 100 заметок")
	}
	return result.LastInsertId()
}

func findIrisNote(database *sql.DB, chatID int64, reference string) (irisNote, error) {
	var note irisNote
	// Prefer an exact name, so numeric titles are not inaccessible.
	err := database.QueryRow(`SELECT id, name, body FROM iris_notes WHERE chat_id = ? AND name_key = ?`, chatID, strings.ToLower(reference)).Scan(&note.ID, &note.Name, &note.Body)
	if errors.Is(err, sql.ErrNoRows) {
		id, _ := strconv.ParseInt(reference, 10, 64)
		err = database.QueryRow(`SELECT id, name, body FROM iris_notes WHERE chat_id = ? AND id = ?`, chatID, id).Scan(&note.ID, &note.Name, &note.Body)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return note, errors.New("заметка не найдена")
	}
	return note, err
}

func irisBodyMarkup(msg *telego.Message, body string) string {
	// Extract the original first line, including prefixes, to preserve entity offsets.
	if msg != nil && len(msg.Entities) > 0 {
		line, _, ok := strings.Cut(msg.Text, "\n")
		if ok {
			return renderRulesTextFromEntities(msg.Text, msg.Entities, line)
		}
	}
	return sanitizeRulesMarkup(body)
}

func handleIrisNotes(bot *telego.Bot, msg *telego.Message, text, key string) error {
	line, body, _ := strings.Cut(text, "\n")
	line = strings.TrimSpace(line)
	low := strings.ToLower(line)
	if key == "notes_list" {
		page := parsePageArg(line)
		var total int
		if err := db.QueryRow(`SELECT COUNT(*) FROM iris_notes WHERE chat_id = ?`, msg.Chat.ID).Scan(&total); err != nil {
			return err
		}
		page, pages, offset := getPageBounds(total, page, 10)
		if total == 0 {
			sendMsgPlain(bot, msg.Chat.ID, "📝 | Заметок пока нет.")
			return nil
		}
		rows, err := db.Query(`SELECT id, name FROM iris_notes WHERE chat_id = ? ORDER BY id LIMIT 10 OFFSET ?`, msg.Chat.ID, offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		out := "📝 <b>Заметки</b>\n"
		for rows.Next() {
			var id int64
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				return err
			}
			out += fmt.Sprintf("\n%d. %s", id, html.EscapeString(name))
		}
		sendMsg(bot, msg.Chat.ID, fmt.Sprintf("%s\n\nСтраница %d/%d\nВызов: заметка {название или номер}", out, page, pages))
		return rows.Err()
	}
	prefix := "заметка"
	for _, candidate := range []string{"~название заметки", "текст заметки", "+заметка", "-заметка", "~заметка"} {
		if irisStarts(low, candidate) {
			prefix = candidate
			break
		}
	}
	ref := strings.TrimSpace(line[len(prefix):])
	if prefix == "+заметка" {
		id, err := createIrisNote(db, msg.Chat.ID, msg.From.ID, ref, irisBodyMarkup(msg, body))
		if err == nil {
			sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("📝 | Заметка №%d создана.", id))
		}
		return err
	}
	note, err := findIrisNote(db, msg.Chat.ID, ref)
	if err != nil {
		return err
	}
	switch prefix {
	case "заметка":
		sendMsg(bot, msg.Chat.ID, "📝 <b>"+html.EscapeString(note.Name)+"</b>\n\n"+note.Body)
		return nil
	case "-заметка":
		err = irisRequireAffected(db.Exec(`DELETE FROM iris_notes WHERE chat_id = ? AND id = ?`, msg.Chat.ID, note.ID))
	case "~название заметки":
		body = strings.TrimSpace(body)
		if err := validateIrisNoteName(body); err != nil {
			return err
		}
		err = irisRequireAffected(db.Exec(`UPDATE iris_notes SET name = ?, name_key = ? WHERE chat_id = ? AND id = ?`, body, strings.ToLower(body), msg.Chat.ID, note.ID))
	default:
		if prefix == "текст заметки" {
			body = html.EscapeString(body)
		} else {
			body = irisBodyMarkup(msg, body)
		}
		if body == "" || utf16Len(body) > 4000 {
			return errors.New("нужен текст с новой строки, до 4000 символов с учётом разметки")
		}
		err = irisRequireAffected(db.Exec(`UPDATE iris_notes SET body = ? WHERE chat_id = ? AND id = ?`, body, msg.Chat.ID, note.ID))
	}
	if err == nil {
		sendMsgPlain(bot, msg.Chat.ID, "✅ | Готово.")
	}
	return err
}
