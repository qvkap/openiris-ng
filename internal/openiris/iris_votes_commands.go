package openiris

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
)

func irisVoteCounts(id int64) (int, int, error) {
	var yes, no int
	err := db.QueryRow(`SELECT COALESCE(SUM(choice=1),0),COALESCE(SUM(choice=-1),0) FROM iris_vote_ballots WHERE vote_id=?`, id).Scan(&yes, &no)
	return yes, no, err
}

func irisVoteCard(vote irisCommandVote) (string, *telego.InlineKeyboardMarkup, error) {
	yes, no, err := irisVoteCounts(vote.ID)
	if err != nil {
		return "", nil, err
	}
	status := map[string]string{"publishing": "Публикуется", "open": "Открыто", "evaluating": "Проверка голосов", "executing": "Передача команды", "dispatched": "Команда передана обработчику", "rejected": "Отклонено / помилование", "cancelled": "Отменено", "expired": "Истекли 24 часа", "failed": "Остановлено без автоматического повтора"}[vote.Status]
	out := fmt.Sprintf("🗳 <b>Голосование №<code>%d</code></b>\nАвтор: <a href=\"tg://user?id=%d\">%d</a>\n<pre>%s</pre>\nЗаписано за: %d · против: %d · порог: %d\nРанг голосующих: %d+\nСостояние: %s", vote.ID, vote.AuthorID, vote.AuthorID, html.EscapeString(safeSubstring(vote.Payload, 1000)), yes, no, vote.Threshold, vote.MinRank, status)
	if vote.TargetID > 0 {
		out += fmt.Sprintf("\nЦель (постоянный ID): <code>%d</code>", vote.TargetID)
	}
	if vote.LastError != "" {
		out += "\n" + html.EscapeString(vote.LastError)
	}
	out += "\nПеред исполнением участие, ранги и ДК проверяются заново. Результат команды — отдельным ответом."
	kb := tu.InlineKeyboard()
	if vote.Status == "open" {
		kb = tu.InlineKeyboard(tu.InlineKeyboardRow(
			tu.InlineKeyboardButton("✅ За").WithCallbackData(fmt.Sprintf("iv_%d_1", vote.ID)),
			tu.InlineKeyboardButton("❌ Против").WithCallbackData(fmt.Sprintf("iv_%d_-1", vote.ID)),
			tu.InlineKeyboardButton("Убрать голос").WithCallbackData(fmt.Sprintf("iv_%d_0", vote.ID)),
		))
	}
	return out, kb, nil
}

func refreshIrisVoteCard(bot *telego.Bot, chatID, id int64) {
	vote, err := loadIrisCommandVote(db, chatID, id)
	if err != nil || vote.MessageID <= 0 {
		return
	}
	text, kb, err := irisVoteCard(vote)
	if err != nil {
		return
	}
	// A failed/deleted card cannot roll back a recorded vote or repeat execution.
	_, _ = bot.EditMessageText(&telego.EditMessageTextParams{ChatID: tu.ID(chatID), MessageID: vote.MessageID, Text: text, ParseMode: telego.ModeHTML, ReplyMarkup: kb})
}

func publishIrisVote(bot *telego.Bot, msg *telego.Message, kind string, threshold, rank int, payload string) error {
	text, key, err := irisVotableCommand(payload)
	if err != nil {
		return err
	}
	actorRank, active, err := irisVoteMemberRank(bot, msg.Chat.ID, msg.From.ID)
	if err != nil {
		return err
	}
	startKey := "vote_start"
	if kind == "ban" {
		startKey = "ban_vote_start"
	}
	if !active || !irisVoteHasAccess(msg.Chat.ID, startKey, actorRank) || !irisVoteHasAccess(msg.Chat.ID, key, actorRank) {
		return errors.New("автору нужен текущий доступ и к запуску голосования, и к самой команде")
	}
	text, snapshot, targetID, err := irisVoteSnapshot(msg, text, key)
	if err != nil {
		return err
	}
	vote := irisCommandVote{ChatID: msg.Chat.ID, ThreadID: msg.MessageThreadID, SourceMessageID: msg.MessageID, AuthorID: msg.From.ID, Kind: kind, TargetID: targetID, Threshold: threshold, MinRank: rank, Payload: text, Key: key, Context: snapshot}
	id, err := createIrisCommandVote(db, vote, time.Now())
	if err != nil {
		return err
	}
	vote.ID = id
	vote.Status = "open"
	text, kb, err := irisVoteCard(vote)
	if err == nil {
		var sent *telego.Message
		sent, err = bot.SendMessage(&telego.SendMessageParams{ChatID: tu.ID(vote.ChatID), MessageThreadID: vote.ThreadID, Text: text, ParseMode: telego.ModeHTML, ReplyMarkup: kb})
		if err == nil && sent != nil && sent.MessageID > 0 {
			result, saveErr := db.Exec(`UPDATE iris_command_votes SET message_id=?,status='open' WHERE id=? AND status='publishing'`, sent.MessageID, id)
			if saveErr == nil {
				if n, _ := result.RowsAffected(); n == 1 {
					return nil
				}
			}
		}
	}
	_, _ = db.Exec(`UPDATE iris_command_votes SET status='failed',last_error='Публикация не подтверждена; не повторяется автоматически' WHERE id=? AND status='publishing'`, id)
	return errors.New("не удалось подтвердить публикацию голосования; команда не выполнялась")
}

func irisVoteTarget(msg *telego.Message, args []string) (int64, error) {
	if len(args) > 1 {
		return 0, errors.New("укажите одного участника: ответ, ID или @username")
	}
	id := irisEconomyTarget(msg, args)
	if id <= 0 {
		return 0, errors.New("участник не найден; используйте ответ, ID или известный боту @username")
	}
	return id, nil
}

func handleIrisVotes(bot *telego.Bot, msg *telego.Message, text, key string) error {
	if msg.From == nil || msg.From.IsBot || msg.SenderChat != nil || (msg.Chat.Type != telego.ChatTypeGroup && msg.Chat.Type != telego.ChatTypeSupergroup) {
		return errors.New("голосования доступны участникам группы от своего имени")
	}
	line, _, body := strings.Cut(text, "\n")
	parts := strings.Fields(line)
	low := strings.ToLower(line)
	if key == "vote_start" {
		threshold, rank, payload, err := parseIrisCommandVote(text)
		if err != nil {
			return err
		}
		return publishIrisVote(bot, msg, "command", threshold, rank, payload)
	}
	if key == "ban_vote_start" {
		args := parts[1:]
		threshold, rank := 5, 0
		if len(args) >= 3 || (len(args) == 2 && msg.ReplyToMessage != nil) {
			var err error
			threshold, err = strconv.Atoi(args[0])
			if err != nil || threshold < 1 || threshold > 100 {
				return errors.New("число голосов: 1…100")
			}
			rank, err = strconv.Atoi(args[1])
			if err != nil || rank < 0 || rank > 5 {
				return errors.New("ранг голосующих: 0…5")
			}
			args = args[2:]
		}
		id, err := irisVoteTarget(msg, args)
		if err != nil {
			return err
		}
		payload := "бан " + strconv.FormatInt(id, 10)
		if body {
			_, reason, _ := strings.Cut(text, "\n")
			payload += "\n" + reason
		}
		// Do not let a conflicting reply override the explicit ГБ target.
		copy := *msg
		copy.ReplyToMessage = nil
		return publishIrisVote(bot, &copy, "ban", threshold, rank, payload)
	}
	if body {
		return errors.New("эта команда голосования не принимает текст с новой строки")
	}
	if low == "гк список" || low == "гб список" {
		kind := "command"
		if low == "гб список" {
			kind = "ban"
		}
		rows, err := db.Query(`SELECT id,threshold,min_rank,payload FROM iris_command_votes WHERE chat_id=? AND kind=? AND status='open' AND expires_at>? ORDER BY id LIMIT 20`, msg.Chat.ID, kind, time.Now().Unix())
		if err != nil {
			return err
		}
		var out strings.Builder
		out.WriteString("🗳 Открытые голосования этого чата:\n")
		for rows.Next() {
			var id int64
			var threshold, rank int
			var payload string
			if err := rows.Scan(&id, &threshold, &rank, &payload); err != nil {
				rows.Close()
				return err
			}
			fmt.Fprintf(&out, "№%d · порог %d · ранг %d+ · %s\n", id, threshold, rank, strings.ReplaceAll(safeSubstring(payload, 70), "\n", " "))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		sendMsgPlain(bot, msg.Chat.ID, out.String())
		return nil
	}
	var id int64
	if irisStarts(low, "гб инфо", "гб стоп") {
		target, err := irisVoteTarget(msg, parts[2:])
		if err != nil {
			return err
		}
		if err := db.QueryRow(`SELECT id FROM iris_command_votes WHERE chat_id=? AND kind='ban' AND target_id=? ORDER BY id DESC LIMIT 1`, msg.Chat.ID, target).Scan(&id); err != nil {
			return errors.New("голосование за бан этого участника не найдено")
		}
	} else {
		index := 2
		if key == "vote_cancel" {
			index = 1
		}
		if len(parts) != index+1 {
			return errors.New("укажите номер голосования")
		}
		var err error
		id, err = strconv.ParseInt(parts[index], 10, 64)
		if err != nil || id <= 0 {
			return errors.New("некорректный номер голосования")
		}
	}
	if key == "vote_cast" {
		choice := 2
		switch strings.ToLower(parts[1]) {
		case "за":
			choice = 1
		case "против":
			choice = -1
		case "убрать":
			choice = 0
		}
		return applyIrisVote(bot, msg.Chat.ID, id, msg.From.ID, choice, 0, 0, false)
	}
	lock := &irisVoteLocks[uint64(id)%uint64(len(irisVoteLocks))]
	lock.Lock()
	defer lock.Unlock()
	vote, err := loadIrisCommandVote(db, msg.Chat.ID, id)
	if err != nil {
		return err
	}
	if key == "vote_cancel" {
		rank, active, err := irisVoteMemberRank(bot, msg.Chat.ID, msg.From.ID)
		if err != nil {
			return err
		}
		if !active {
			return errors.New("нужно состоять в чате")
		}
		if !irisVoteHasAccess(msg.Chat.ID, "vote_cancel", rank) {
			return errors.New("нет текущего доступа к отмене голосования")
		}
		if vote.AuthorID != msg.From.ID && rank < 5 {
			var authorRank int
			err = db.QueryRow(`SELECT rank FROM users WHERE chat_id=? AND user_id=?`, msg.Chat.ID, vote.AuthorID).Scan(&authorRank)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if rank < 1 || rank <= authorRank {
				return errors.New("отменить может автор или вышестоящий модератор")
			}
		}
		if err := irisRequireAffected(db.Exec(`UPDATE iris_command_votes SET status='cancelled' WHERE chat_id=? AND id=? AND status='open'`, msg.Chat.ID, id)); err != nil {
			return errors.New("голосование уже закрыто или исполняется")
		}
		refreshIrisVoteCard(bot, msg.Chat.ID, id)
		sendMsgPlain(bot, msg.Chat.ID, fmt.Sprintf("🗳 | Голосование №%d отменено.", id))
		return nil
	}
	if vote.Status == "open" && vote.ExpiresAt <= time.Now().Unix() {
		_, _ = db.Exec(`UPDATE iris_command_votes SET status='expired' WHERE id=? AND status='open'`, id)
		vote.Status = "expired"
	}
	card, _, err := irisVoteCard(vote)
	if err != nil {
		return err
	}
	_, err = bot.SendMessage(&telego.SendMessageParams{ChatID: tu.ID(msg.Chat.ID), MessageThreadID: msg.MessageThreadID, Text: card, ParseMode: telego.ModeHTML})
	return err
}

func applyIrisVote(bot *telego.Bot, chatID, id, userID int64, choice, cardID, threadID int, callback bool) error {
	return applyIrisVoteAndAcknowledge(bot, chatID, id, userID, choice, cardID, threadID, callback, nil)
}

func applyIrisVoteAndAcknowledge(bot *telego.Bot, chatID, id, userID int64, choice, cardID, threadID int, callback bool, recorded func()) error {
	if chatID == 0 || id <= 0 || userID <= 0 || choice < -1 || choice > 2 {
		return errors.New("недопустимый чат или голосование")
	}
	lock := &irisVoteLocks[uint64(id)%uint64(len(irisVoteLocks))]
	lock.Lock()
	defer lock.Unlock()
	vote, err := loadIrisCommandVote(db, chatID, id)
	if err != nil {
		return err
	}
	if callback && (vote.MessageID != cardID || vote.ThreadID != threadID) {
		return errors.New("кнопка не относится к исходному сообщению голосования")
	}
	if vote.Status == "open" && vote.ExpiresAt <= time.Now().Unix() {
		_, _ = db.Exec(`UPDATE iris_command_votes SET status='expired' WHERE id=? AND status='open'`, id)
		vote.Status = "expired"
	}
	if vote.Status != "open" {
		refreshIrisVoteCard(bot, chatID, id)
		return errors.New("голосование уже закрыто или проверяется")
	}
	rank, active, err := irisVoteMemberRank(bot, chatID, userID)
	if err != nil {
		return err
	}
	if !active || !irisVoteHasAccess(chatID, "vote_cast", rank) || (choice != 0 && rank < vote.MinRank) {
		return errors.New("недостаточно текущих прав для участия в голосовании")
	}
	if choice != 2 {
		if err := castIrisVote(db, chatID, id, userID, choice, time.Now()); err != nil {
			return err
		}
	}
	// Telegram callback answers expire quickly. Acknowledge the recorded ballot
	// before rechecking up to 200 members; the card carries the final outcome.
	if recorded != nil {
		recorded()
	}
	err = evaluateIrisVote(bot, vote)
	refreshIrisVoteCard(bot, chatID, id)
	return err
}

func evaluateIrisVote(bot *telego.Bot, vote irisCommandVote) error {
	claimed, err := claimIrisCommandVote(db, vote.ChatID, vote.ID, time.Now())
	if err != nil || !claimed {
		return err
	}
	status, note := "open", ""
	defer func() {
		if _, err := db.Exec(`UPDATE iris_command_votes SET status=?,last_error=? WHERE id=? AND status IN ('evaluating','executing')`, status, note, vote.ID); err != nil {
			log.Printf("vote finish: %v", err)
		}
	}()
	rows, err := db.Query(`SELECT user_id,choice FROM iris_vote_ballots WHERE vote_id=? ORDER BY user_id`, vote.ID)
	if err != nil {
		return err
	}
	type ballot struct {
		userID int64
		choice int
	}
	var ballots []ballot
	for rows.Next() {
		var b ballot
		if err := rows.Scan(&b.userID, &b.choice); err != nil {
			rows.Close()
			return err
		}
		ballots = append(ballots, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	yes, no := 0, 0
	for _, b := range ballots {
		rank, active, err := irisVoteMemberRank(bot, vote.ChatID, b.userID)
		if err != nil {
			note = "Пересчёт отложен: Telegram не подтвердил участие. Используйте «гк проверить №»."
			return err
		}
		if !active || rank < vote.MinRank || !irisVoteHasAccess(vote.ChatID, "vote_cast", rank) {
			continue
		}
		if b.choice == 1 {
			yes++
		} else {
			no++
		}
	}
	if no >= vote.Threshold {
		status = "rejected"
		return nil
	}
	if yes < vote.Threshold {
		note = "Часть голосов не учитывается: участники вышли, понижены или потеряли ДК."
		return nil
	}
	if time.Now().Unix() >= vote.ExpiresAt {
		status = "expired"
		return nil
	}
	rank, active, err := irisVoteMemberRank(bot, vote.ChatID, vote.AuthorID)
	if err != nil {
		note = "Пересчёт отложен: Telegram не подтвердил участие автора. Используйте «гк проверить №»."
		return err
	}
	if !active || !irisVoteHasAccess(vote.ChatID, vote.startKey(), rank) || !irisVoteHasAccess(vote.ChatID, vote.Key, rank) {
		status = "failed"
		note = "Автор вышел из чата или потерял доступ к голосованию/команде."
		return nil
	}
	var ctx irisTimerContext
	if err := json.Unmarshal([]byte(vote.Context), &ctx); err != nil {
		status = "failed"
		note = "Недопустимый сохранённый контекст."
		return errors.New(note)
	}
	text, key, err := irisVotableCommand(vote.Payload)
	if err != nil || key != vote.Key || text != vote.Payload || vote.ChatID == 0 || ctx.Chat.ID != vote.ChatID || ctx.User.ID != vote.AuthorID || ctx.User.IsBot || ctx.ThreadID != vote.ThreadID || ctx.MessageID != vote.SourceMessageID {
		status = "failed"
		note = "Сохранённая команда или её контекст больше не допустимы."
		return errors.New(note)
	}
	if err := irisRequireAffected(db.Exec(`UPDATE iris_command_votes SET status='executing' WHERE id=? AND status='evaluating'`, vote.ID)); err != nil {
		status = "failed"
		return err
	}
	// Set the conservative outcome BEFORE dispatch: a panic/crash must never
	// cause this command to be replayed. Individual handlers report API errors.
	status = "failed"
	note = "Исполнение не подтверждено; автоматического повтора нет."
	msg := &telego.Message{Chat: ctx.Chat, From: &ctx.User, ReplyToMessage: ctx.Reply, MessageID: ctx.MessageID, MessageThreadID: ctx.ThreadID, Text: text}
	// Use the registered-command route, not user-defined RP lookup: an RP
	// added while voting must not shadow the command people approved.
	handled := false
	if irisExtensionKey(text) != "" {
		handled = handleIrisExtension(bot, msg, text)
	} else {
		parts := strings.Fields(text)
		handled = dispatchPrimaryCommand(bot, msg, text, strings.ToLower(text), strings.ToLower(parts[0]), parts, key)
	}
	if !handled {
		return errors.New("обработчик команды больше не доступен")
	}
	status = "dispatched"
	note = ""
	return nil
}

func handleIrisVoteCallback(bot *telego.Bot, call *telego.CallbackQuery, msg *telego.Message) {
	parts := strings.Split(call.Data, "_")
	err := errors.New("некорректная кнопка голосования")
	answered := false
	if len(parts) == 3 && !call.From.IsBot {
		id, idErr := strconv.ParseInt(parts[1], 10, 64)
		choice, choiceErr := strconv.Atoi(parts[2])
		if idErr == nil && choiceErr == nil && (choice == 1 || choice == 0 || choice == -1) {
			err = applyIrisVoteAndAcknowledge(bot, msg.Chat.ID, id, call.From.ID, choice, msg.MessageID, msg.MessageThreadID, true, func() {
				answered = true
				_ = bot.AnswerCallbackQuery(tu.CallbackQuery(call.ID).WithText("Голос записан. Пересчёт и результат — в сообщении."))
			})
		}
	}
	if answered {
		return
	}
	answer := tu.CallbackQuery(call.ID).WithText("Голос учтён; актуальное состояние — в сообщении.")
	if err != nil {
		answer = tu.CallbackQuery(call.ID).WithText(safeSubstring(err.Error(), 150)).WithShowAlert()
	}
	_ = bot.AnswerCallbackQuery(answer)
}

func recoverIrisVotes(database *sql.DB, now time.Time) error {
	if _, err := database.Exec(`UPDATE iris_command_votes SET status='failed',last_error='Процесс прерван; публикация/исполнение не повторяются автоматически' WHERE status IN ('publishing','evaluating','executing')`); err != nil {
		return err
	}
	_, err := database.Exec(`UPDATE iris_command_votes SET status='expired' WHERE status='open' AND expires_at<=?`, now.Unix())
	return err
}

func startIrisVoteWorker() func() {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	if err := recoverIrisVotes(db, time.Now()); err != nil {
		log.Printf("votes recovery: %v", err)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if _, err := db.Exec(`UPDATE iris_command_votes SET status='expired' WHERE status='open' AND expires_at<=?`, now.Unix()); err != nil {
					log.Printf("votes expiry: %v", err)
				}
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}
