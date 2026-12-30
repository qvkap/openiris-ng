package openiris

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

type irisVoteTestAPI struct {
	mu         sync.Mutex
	status     map[int64]string
	failUser   int64
	failMethod string
	calls      map[string]int
	methods    []string
	texts      []string
	banIDs     []int64
	threads    []int
}

func irisVoteFixture(t *testing.T) (*sql.DB, *telego.Bot, *irisVoteTestAPI) {
	t.Helper()
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	oldAllowed, oldMe := allowedChatID, meUser
	allowedChatID = -100123
	meUser = &telego.User{ID: 999, IsBot: true, Username: "test_bot"}
	t.Cleanup(func() { allowedChatID = oldAllowed; meUser = oldMe })
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank,username,first_name) VALUES(10,-100123,5,'author','Author'),(20,-100123,0,'target','Target'),(30,-100123,0,'voter','Voter'),(40,-100123,0,'other','Other'),(50,-100123,5,'admin','Admin')`); err != nil {
		t.Fatal(err)
	}
	api := &irisVoteTestAPI{status: map[int64]string{}, calls: map[string]int{}}
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var input struct {
			UserID   int64  `json:"user_id"`
			Text     string `json:"text"`
			ThreadID int    `json:"message_thread_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		method := path.Base(r.URL.Path)
		api.mu.Lock()
		defer api.mu.Unlock()
		api.calls[method]++
		api.methods = append(api.methods, method)
		if input.Text != "" {
			api.texts = append(api.texts, input.Text)
		}
		if method == api.failMethod || (method == "getChatMember" && input.UserID == api.failUser) {
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"test failure"}`)
			return
		}
		switch method {
		case "getChatMember":
			status := api.status[input.UserID]
			if status == "" {
				status = "member"
			}
			isMember := true
			if status == "restricted-out" {
				status = "restricted"
				isMember = false
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"status":%q,"user":{"id":%d,"is_bot":%t,"first_name":"User"},"is_member":%t}}`, status, input.UserID, input.UserID == 999, isMember)
		case "sendMessage", "editMessageText":
			if method == "sendMessage" {
				api.threads = append(api.threads, input.ThreadID)
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"chat":{"id":-100123,"type":"supergroup"}}}`, 500+api.calls["sendMessage"])
		case "banChatMember":
			api.banIDs = append(api.banIDs, input.UserID)
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		default:
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	})
	return database, bot, api
}

func irisVoteMessage(userID int64, messageID int) *telego.Message {
	return &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: userID}, MessageID: messageID, MessageThreadID: 7}
}

func irisStartTestVote(t *testing.T, bot *telego.Bot, text string, sourceID int) irisCommandVote {
	t.Helper()
	msg := irisVoteMessage(10, sourceID)
	msg.Text = text
	if err := handleIrisVotes(bot, msg, text, irisVoteCommandKey(text)); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.QueryRow(`SELECT id FROM iris_command_votes WHERE source_message_id=?`, sourceID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	vote, err := loadIrisCommandVote(db, msg.Chat.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return vote
}

func irisAssertVoteStatus(t *testing.T, id int64, want string) irisCommandVote {
	t.Helper()
	vote, err := loadIrisCommandVote(db, -100123, id)
	if err != nil {
		t.Fatal(err)
	}
	if vote.Status != want {
		t.Fatalf("vote %d status=%s want=%s note=%s", id, vote.Status, want, vote.LastError)
	}
	return vote
}

func TestIrisVoteSyntax(t *testing.T) {
	for text, want := range map[string]string{
		"+ГК 2 пинг": "vote_start", "-ГК 1": "vote_cancel", "ГБ стоп @target": "vote_cancel", "ГБ инфо @target": "vote_view", "гк список": "vote_view", "гк инфо 1": "vote_view", "ГК за 1": "vote_cast", "гк против 1": "vote_cast", "гк убрать 1": "vote_cast", "гк проверить 1": "vote_cast", "гб @target": "ban_vote_start", "гб список": "vote_view", "гбстоп": "", "+гкд": "",
	} {
		if got := irisExtensionKey(text); got != want {
			t.Errorf("%q: %q want %q", text, got, want)
		}
	}
	for _, text := range []string{"+гк 0 пинг", "+гк 101 пинг", "+гк 2 6 пинг", "+гк 2 -1 пинг", "+гк 2 0", "+гк x пинг", "+гк 2 " + strings.Repeat("😀", 2001)} {
		if _, _, _, err := parseIrisCommandVote(text); err == nil {
			t.Errorf("accepted %q", safeSubstring(text, 60))
		}
	}
	threshold, rank, payload, err := parseIrisCommandVote(" +ГК 2 3 +заметка ИмЯ\n<b>Текст 😀</b>\nВторая строка ")
	if err != nil || threshold != 2 || rank != 3 || payload != "+заметка ИмЯ\n<b>Текст 😀</b>\nВторая строка" {
		t.Fatalf("parse: %d %d %q %v", threshold, rank, payload, err)
	}
	if n, r, p, err := parseIrisCommandVote("+гк 5 пинг"); err != nil || n != 5 || r != 0 || p != "пинг" {
		t.Fatalf("default rank: %d %d %q %v", n, r, p, err)
	}
	for _, name := range []string{"гб начать", "гк начать", "гб список", "участие в голосовании", "отмена голосования"} {
		if _, ok := resolveIrisCommandSetting(name); !ok {
			t.Errorf("missing ДК %q", name)
		}
	}
}

func TestIrisVotePayloadAllowlist(t *testing.T) {
	old := meUser
	meUser = &telego.User{Username: "test_bot"}
	t.Cleanup(func() { meUser = old })
	for _, text := range []string{"пинг", "/ban@test_bot 20", "+заметка ИмЯ\nТекст", "!темы", "гб список"} {
		_, _, err := irisVotableCommand(text)
		if (text == "гб список") != (err != nil) {
			t.Errorf("allowlist %q: %v", text, err)
		}
	}
	for _, text := range []string{"", "+гк 1 пинг", "гб 20", "таймер 1 минута\nпинг", "панель", "чек abc", "передать 10 20", "биржа выпуск 100 20", "+модер 5 20", "разжаловать меня", "обнять", "//ban 20", "/ban@other_bot 20", "анонимизация"} {
		if _, _, err := irisVotableCommand(text); err == nil {
			t.Errorf("unsafe vote payload accepted: %q", text)
		}
	}
}

func TestIrisVoteRoundTripAndOnce(t *testing.T) {
	_, bot, api := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 2 0 пинг", 100)
	if vote.Status != "open" || vote.MessageID == 0 || vote.ThreadID != 7 || vote.AuthorID != 10 {
		t.Fatalf("bad vote: %+v", vote)
	}
	if yes, no, err := irisVoteCounts(vote.ID); err != nil || yes != 0 || no != 0 {
		t.Fatal("author voted automatically", yes, no, err)
	}
	cast := func(uid int64, choice int) {
		t.Helper()
		if err := applyIrisVote(bot, vote.ChatID, vote.ID, uid, choice, vote.MessageID, 7, true); err != nil {
			t.Fatal(err)
		}
	}
	cast(20, 1)
	cast(20, 1)
	irisAssertVoteStatus(t, vote.ID, "open")
	cast(20, -1)
	if yes, no, _ := irisVoteCounts(vote.ID); yes != 0 || no != 1 {
		t.Fatal("choice not replaced", yes, no)
	}
	cast(20, 0)
	if yes, no, _ := irisVoteCounts(vote.ID); yes != 0 || no != 0 {
		t.Fatal("choice not removed", yes, no)
	}
	cast(20, 1)
	cast(30, 1)
	irisAssertVoteStatus(t, vote.ID, "dispatched")
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 1, vote.MessageID, 7, true); err == nil {
		t.Fatal("closed vote accepted")
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	count := 0
	for _, text := range api.texts {
		if strings.Contains(text, "Понг!") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("command dispatched %d times", count)
	}
	if api.threads[0] != 7 {
		t.Fatal("card sent in wrong forum topic")
	}
}

func TestIrisVoteRejectsForgedCallbacks(t *testing.T) {
	_, bot, _ := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 2 пинг", 100)
	for _, tc := range []struct {
		chat         int64
		card, thread int
	}{{-200, vote.MessageID, 7}, {vote.ChatID, vote.MessageID + 1, 7}, {vote.ChatID, vote.MessageID, 8}} {
		if err := applyIrisVote(bot, tc.chat, vote.ID, 20, 1, tc.card, tc.thread, true); err == nil {
			t.Errorf("forged callback accepted: %+v", tc)
		}
	}
	if yes, _, _ := irisVoteCounts(vote.ID); yes != 0 {
		t.Fatal("forged callback recorded")
	}
	if _, err := loadIrisCommandVote(db, -200, vote.ID); err == nil {
		t.Fatal("cross-chat read")
	}
}

func TestIrisVoteCurrentVoterEligibility(t *testing.T) {
	for _, mode := range []string{"left", "kicked", "restricted-out", "rank", "dk", "api"} {
		t.Run(mode, func(t *testing.T) {
			database, bot, api := irisVoteFixture(t)
			if _, err := database.Exec(`UPDATE users SET rank=1 WHERE user_id IN (20,30,40)`); err != nil {
				t.Fatal(err)
			}
			vote := irisStartTestVote(t, bot, "+гк 2 1 пинг", 100)
			if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "rank":
				_, _ = database.Exec(`UPDATE users SET rank=0 WHERE user_id=20`)
			case "dk":
				appCfgMu.Lock()
				appCfg.CommandSettings["vote_cast"] = commandSettingConfig{Enabled: true, MinRank: 2}
				appCfgMu.Unlock()
				_, _ = database.Exec(`UPDATE users SET rank=2 WHERE user_id IN (30,40)`)
			case "api":
				api.mu.Lock()
				api.failUser = 20
				api.mu.Unlock()
			default:
				api.mu.Lock()
				api.status[20] = mode
				api.mu.Unlock()
			}
			err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 1, 0, 0, false)
			if (mode == "api") != (err != nil) {
				t.Fatalf("evaluation mode=%s err=%v", mode, err)
			}
			irisAssertVoteStatus(t, vote.ID, "open")
			if mode == "api" {
				api.mu.Lock()
				api.failUser = 0
				api.mu.Unlock()
				if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 2, 0, 0, false); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := applyIrisVote(bot, vote.ChatID, vote.ID, 40, 1, 0, 0, false); err != nil {
					t.Fatal(err)
				}
			}
			irisAssertVoteStatus(t, vote.ID, "dispatched")
		})
	}
}

func TestIrisVoteRejectsIneligibleNewVotes(t *testing.T) {
	database, bot, api := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 2 1 пинг", 100)
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err == nil {
		t.Fatal("low rank accepted")
	}
	_, _ = database.Exec(`UPDATE users SET rank=1 WHERE user_id=20`)
	api.mu.Lock()
	api.status[20] = "restricted-out"
	api.mu.Unlock()
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err == nil {
		t.Fatal("nonmember accepted")
	}
	api.mu.Lock()
	api.status[20] = "restricted"
	api.mu.Unlock()
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err != nil {
		t.Fatal("restricted member rejected", err)
	}
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 999, 1, 0, 0, false); err == nil {
		t.Fatal("bot accepted")
	}
}

func TestIrisVoteRechecksAuthor(t *testing.T) {
	for _, mode := range []string{"left", "rank", "start-dk", "command-dk"} {
		t.Run(mode, func(t *testing.T) {
			database, bot, api := irisVoteFixture(t)
			vote := irisStartTestVote(t, bot, "+гк 1 пинг", 100)
			switch mode {
			case "left":
				api.mu.Lock()
				api.status[10] = "left"
				api.mu.Unlock()
			case "rank":
				_, _ = database.Exec(`UPDATE users SET rank=0 WHERE user_id=10`)
			default:
				key := "ping"
				if mode == "start-dk" {
					key = "vote_start"
				}
				appCfgMu.Lock()
				appCfg.CommandSettings[key] = commandSettingConfig{Enabled: false, MinRank: 0}
				appCfgMu.Unlock()
			}
			if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err != nil {
				t.Fatal(err)
			}
			irisAssertVoteStatus(t, vote.ID, "failed")
			api.mu.Lock()
			defer api.mu.Unlock()
			for _, text := range api.texts {
				if strings.Contains(text, "Понг!") {
					t.Fatal("revoked author dispatched command")
				}
			}
		})
	}
}

func TestIrisVoteBanPardonAndStableTarget(t *testing.T) {
	database, bot, api := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "гб 1 0 @target\nПричина 😀", 100)
	if vote.Kind != "ban" || vote.TargetID != 20 || !strings.HasPrefix(vote.Payload, "бан 20\n") {
		t.Fatalf("bad ban vote: %+v", vote)
	}
	if _, err := database.Exec(`UPDATE users SET username=CASE user_id WHEN 20 THEN 'renamed' WHEN 40 THEN 'target' ELSE username END`); err != nil {
		t.Fatal(err)
	}
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 1, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, vote.ID, "dispatched")
	api.mu.Lock()
	if len(api.banIDs) != 1 || api.banIDs[0] != 20 {
		t.Fatalf("ban target moved: %v", api.banIDs)
	}
	api.mu.Unlock()
	vote = irisStartTestVote(t, bot, "гб 1 0 40", 101)
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, -1, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, vote.ID, "rejected")
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.banIDs) != 1 {
		t.Fatal("pardon issued ban")
	}
}

func TestIrisVoteBanHierarchyAtExecution(t *testing.T) {
	database, bot, api := irisVoteFixture(t)
	appCfgMu.Lock()
	appCfg.CommandSettings["ban"] = commandSettingConfig{Enabled: true, MinRank: 1}
	appCfgMu.Unlock()
	_, _ = database.Exec(`UPDATE users SET rank=3 WHERE user_id=10`)
	vote := irisStartTestVote(t, bot, "гб 1 0 20", 100)
	_, _ = database.Exec(`UPDATE users SET rank=4 WHERE user_id=20`)
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 1, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, vote.ID, "dispatched") // Dispatch is not a claim of success.
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.banIDs) != 0 {
		t.Fatal("vote bypassed hierarchy")
	}
}

func TestIrisVoteCancellationAndViews(t *testing.T) {
	_, bot, _ := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "гб 20", 100)
	for _, text := range []string{"гб список", "гк список", "гб инфо @target", fmt.Sprintf("гк инфо %d", vote.ID)} {
		if err := handleIrisVotes(bot, irisVoteMessage(30, 200), text, irisVoteCommandKey(text)); err != nil {
			t.Fatal(text, err)
		}
	}
	text := fmt.Sprintf("-гк %d", vote.ID)
	if err := handleIrisVotes(bot, irisVoteMessage(30, 200), text, "vote_cancel"); err == nil {
		t.Fatal("unrelated user cancelled vote")
	}
	if err := handleIrisVotes(bot, irisVoteMessage(10, 200), "гб стоп @target", "vote_cancel"); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, vote.ID, "cancelled")
	vote = irisStartTestVote(t, bot, "+гк 1 пинг", 101)
	if err := handleIrisVotes(bot, irisVoteMessage(50, 201), fmt.Sprintf("-гк %d", vote.ID), "vote_cancel"); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, vote.ID, "cancelled")
}

func TestIrisVoteMultilineAndEscaping(t *testing.T) {
	database, bot, _ := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 1 +заметка ИмЯ\n<b>Текст 😀</b>\nВторая строка", 100)
	card, _, err := irisVoteCard(vote)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(card, "<b>Текст") || !strings.Contains(card, "&lt;b&gt;Текст") {
		t.Fatal("payload HTML escaped incorrectly", card)
	}
	if err := applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	note, err := findIrisNote(database, vote.ChatID, "ИмЯ")
	if err != nil {
		t.Fatal(err)
	}
	if note.Name != "ИмЯ" || note.Body != "<b>Текст 😀</b>\nВторая строка" {
		t.Fatalf("payload changed: %+v", note)
	}
}

func TestIrisVotePublicationFailureAndSourceDedup(t *testing.T) {
	_, bot, api := irisVoteFixture(t)
	api.mu.Lock()
	api.failMethod = "sendMessage"
	api.mu.Unlock()
	if err := handleIrisVotes(bot, irisVoteMessage(10, 100), "+гк 1 пинг", "vote_start"); err == nil {
		t.Fatal("publication failure ignored")
	}
	var id int64
	if err := db.QueryRow(`SELECT id FROM iris_command_votes`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, id, "failed")
	api.mu.Lock()
	api.failMethod = ""
	api.mu.Unlock()
	if err := handleIrisVotes(bot, irisVoteMessage(10, 100), "+гк 1 пинг", "vote_start"); err == nil {
		t.Fatal("duplicate source replayed")
	}
	if err := applyIrisVote(bot, -100123, id, 20, 1, 0, 0, false); err == nil {
		t.Fatal("failed publication executed")
	}
}

func TestIrisVoteRepliesAndIdentity(t *testing.T) {
	_, bot, _ := irisVoteFixture(t)
	msg := irisVoteMessage(10, 100)
	msg.ReplyToMessage = irisVoteMessage(20, 90)
	if err := handleIrisVotes(bot, msg, "гб 2 1", "ban_vote_start"); err != nil {
		t.Fatal(err)
	}
	var target int64
	if err := db.QueryRow(`SELECT target_id FROM iris_command_votes WHERE source_message_id=100`).Scan(&target); err != nil || target != 20 {
		t.Fatal("reply target", target, err)
	}
	msg.MessageID = 101
	msg.SenderChat = &telego.Chat{ID: -100123}
	if err := handleIrisVotes(bot, msg, "+гк 1 пинг", "vote_start"); err == nil {
		t.Fatal("anonymous author allowed")
	}
	msg.SenderChat = nil
	msg.From.IsBot = true
	if err := handleIrisVotes(bot, msg, "+гк 1 пинг", "vote_start"); err == nil {
		t.Fatal("bot author allowed")
	}
}

func TestIrisVoteConcurrentExecution(t *testing.T) {
	_, bot, api := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 1 пинг", 100)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = applyIrisVote(bot, vote.ChatID, vote.ID, 20, 1, vote.MessageID, 7, true) }()
	}
	wg.Wait()
	irisAssertVoteStatus(t, vote.ID, "dispatched")
	api.mu.Lock()
	defer api.mu.Unlock()
	count := 0
	for _, text := range api.texts {
		if strings.Contains(text, "Понг!") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("concurrent dispatches: %d", count)
	}
}

func TestIrisVotePersistenceAndRecovery(t *testing.T) {
	database, bot, _ := irisVoteFixture(t)
	votes := []irisCommandVote{}
	for i := 0; i < 5; i++ {
		votes = append(votes, irisStartTestVote(t, bot, "+гк 2 пинг", 100+i))
	}
	for i, status := range []string{"publishing", "evaluating", "executing", "open", "open"} {
		if _, err := database.Exec(`UPDATE iris_command_votes SET status=? WHERE id=?`, status, votes[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = database.Exec(`UPDATE iris_command_votes SET expires_at=? WHERE id=?`, time.Now().Add(-time.Minute).Unix(), votes[3].ID)
	if err := castIrisVote(database, -100123, votes[4].ID, 20, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Reopen a separate SQLite connection, as a fresh process does.
	var filename string
	var seq int
	var name string
	if err := database.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &filename); err != nil {
		t.Fatal(err)
	}
	reopened, err := sql.Open("sqlite3", filename)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := initIrisSchema(reopened); err != nil {
		t.Fatal(err)
	}
	if err := recoverIrisVotes(reopened, time.Now()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		irisAssertVoteStatus(t, votes[i].ID, "failed")
	}
	irisAssertVoteStatus(t, votes[3].ID, "expired")
	irisAssertVoteStatus(t, votes[4].ID, "open")
	if yes, _, _ := irisVoteCounts(votes[4].ID); yes != 1 {
		t.Fatal("open ballots lost on restart")
	}
	if err := applyIrisVote(bot, -100123, votes[4].ID, 30, 1, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	irisAssertVoteStatus(t, votes[4].ID, "dispatched")
}

func TestIrisVoteStorageLimitsAndClaims(t *testing.T) {
	database := irisTestDB(t)
	now := time.Now()
	base := irisCommandVote{ChatID: -1, AuthorID: 10, SourceMessageID: 1, Kind: "command", Threshold: 100, Payload: "пинг", Key: "ping"}
	id, err := createIrisCommandVote(database, base, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`UPDATE iris_command_votes SET status='open' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 200; i++ {
		if err := castIrisVote(database, -1, id, i, 1, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := castIrisVote(database, -1, id, 201, 1, now); err == nil {
		t.Fatal("over 200 voters")
	}
	if err := castIrisVote(database, -1, id, 1, -1, now); err != nil {
		t.Fatal("cannot change vote at limit", err)
	}
	if err := castIrisVote(database, -2, id, 1, 1, now); err == nil {
		t.Fatal("cross-chat ballot")
	}
	if err := castIrisVote(database, -1, id, 1, 1, now.Add(25*time.Hour)); err == nil {
		t.Fatal("expired ballot accepted")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := claimIrisCommandVote(database, -1, id, now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				claimed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("SQL execution claims: %d", claimed)
	}
	for i := 2; i <= 20; i++ {
		base.SourceMessageID = i
		if _, err := createIrisCommandVote(database, base, now); err != nil {
			t.Fatal(err)
		}
	}
	base.SourceMessageID = 21
	if _, err := createIrisCommandVote(database, base, now); err == nil {
		t.Fatal("over 20 active votes")
	}
	base.ChatID = -2
	base.Kind = "ban"
	base.TargetID = 20
	banID, err := createIrisCommandVote(database, base, now)
	if err != nil {
		t.Fatal(err)
	}
	base.SourceMessageID = 22
	if _, err := createIrisCommandVote(database, base, now); err == nil {
		t.Fatal("duplicate active ban vote")
	}
	_, _ = database.Exec(`UPDATE iris_command_votes SET status='open',expires_at=? WHERE id=?`, now.Add(-time.Minute).Unix(), banID)
	if _, err := createIrisCommandVote(database, base, now); err != nil {
		t.Fatal("expired ban blocks new vote", err)
	}
}

func TestIrisVoteCallbackRouteAndEarlyAnswer(t *testing.T) {
	_, bot, api := irisVoteFixture(t)
	vote := irisStartTestVote(t, bot, "+гк 1 пинг", 100)
	msg := irisVoteMessage(999, vote.MessageID)
	call := &telego.CallbackQuery{ID: "callback", From: telego.User{ID: 20}, Message: msg, Data: fmt.Sprintf("iv_%d_1", vote.ID)}
	handleCallbacks(bot, telego.Update{CallbackQuery: call})
	irisAssertVoteStatus(t, vote.ID, "dispatched")
	api.mu.Lock()
	answers, ackAt, checksAfterAck := api.calls["answerCallbackQuery"], -1, 0
	for i, method := range api.methods {
		if method == "answerCallbackQuery" {
			ackAt = i
		}
		if ackAt >= 0 && method == "getChatMember" {
			checksAfterAck++
		}
	}
	api.mu.Unlock()
	if answers != 1 || ackAt < 0 || checksAfterAck == 0 {
		t.Fatalf("callback acknowledged too late: answers=%d checksAfterAck=%d", answers, checksAfterAck)
	}
	call.Data = "iv_nope_2"
	handleCallbacks(bot, telego.Update{CallbackQuery: call})
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.calls["answerCallbackQuery"] != 2 {
		t.Fatal("bad callback not answered")
	}
}

func TestIrisVoteRequiresUnderlyingCommandAtLaunch(t *testing.T) {
	database, bot, _ := irisVoteFixture(t)
	_, _ = database.Exec(`UPDATE users SET rank=1 WHERE user_id=10`)
	if err := handleIrisVotes(bot, irisVoteMessage(10, 100), "гб 20", "ban_vote_start"); err == nil {
		t.Fatal("vote_start bypassed ban ДК")
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_command_votes`).Scan(&count); err != nil || count != 0 {
		t.Fatal("unauthorized vote persisted", count, err)
	}
}

func TestIrisVoteBadContextAndAPIFailureNeverReplay(t *testing.T) {
	for _, mode := range []string{"context", "key", "payload", "api"} {
		t.Run(mode, func(t *testing.T) {
			database, bot, api := irisVoteFixture(t)
			vote := irisStartTestVote(t, bot, "гб 1 0 20", 100)
			switch mode {
			case "context":
				_, _ = database.Exec(`UPDATE iris_command_votes SET context='{}' WHERE id=?`, vote.ID)
			case "key":
				_, _ = database.Exec(`UPDATE iris_command_votes SET command_key='ping' WHERE id=?`, vote.ID)
			case "payload":
				_, _ = database.Exec(`UPDATE iris_command_votes SET payload='панель' WHERE id=?`, vote.ID)
			case "api":
				api.mu.Lock()
				api.failMethod = "banChatMember"
				api.mu.Unlock()
			}
			err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 1, 0, 0, false)
			if mode == "api" {
				if err != nil {
					t.Fatal(err)
				}
				irisAssertVoteStatus(t, vote.ID, "dispatched")
			} else {
				if err == nil {
					t.Fatal("corrupt vote context accepted")
				}
				irisAssertVoteStatus(t, vote.ID, "failed")
			}
			api.mu.Lock()
			callsBefore := api.calls["banChatMember"]
			api.failMethod = ""
			api.mu.Unlock()
			if err := recoverIrisVotes(database, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := applyIrisVote(bot, vote.ChatID, vote.ID, 30, 2, 0, 0, false); err == nil {
				t.Fatal("closed vote replayed")
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if api.calls["banChatMember"] != callsBefore {
				t.Fatal("uncertain ban automatically retried")
			}
		})
	}
}
