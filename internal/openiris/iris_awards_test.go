package openiris

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func TestIrisAwardsValidationAndIsolation(t *testing.T) {
	database := irisUseTestDB(t)
	now := time.Now()
	for _, tc := range []struct {
		user        int64
		degree      int
		description string
		expires     int64
	}{
		{0, 1, "reason", 0}, {20, 0, "reason", 0}, {20, 9, "reason", 0}, {20, 1, " ", 0}, {20, 1, strings.Repeat("😀", 251), 0}, {20, 1, "reason", now.Unix()},
	} {
		if _, err := createIrisAward(database, 1, tc.user, 10, tc.degree, tc.description, tc.expires, now); err == nil {
			t.Errorf("invalid award accepted: %+v", tc)
		}
	}
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,1,2),(11,1,5)`); err != nil {
		t.Fatal(err)
	}
	a, err := createIrisAward(database, 1, 20, 10, 2, "own", 0, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := createIrisAward(database, 1, 20, 11, 8, "protected", 0, now); err != nil {
		t.Fatal(err)
	}
	if _, err := createIrisAward(database, 2, 20, 10, 2, "other chat", 0, now); err != nil {
		t.Fatal(err)
	}
	if _, err := revokeIrisAwards(database, 1, 10, 2, 2, "user_id=?", []any{int64(20)}, now); err == nil {
		t.Fatal("bulk removal ignored protected award")
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards WHERE revoked_at=0`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("partial revocation count=%d err=%v", count, err)
	}
	if n, err := revokeIrisAwards(database, 1, 10, 0, 0, "id=? AND user_id=?", []any{a, int64(20)}, now); err != nil || n != 1 {
		t.Fatalf("author must be able to revoke own medal: %d %v", n, err)
	}
	if n, err := revokeIrisAwards(database, 1, 11, 5, 8, "admin_id=?", []any{int64(11)}, now); err != nil || n != 1 {
		t.Fatalf("issuer removal: %d %v", n, err)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards WHERE chat_id=2 AND revoked_at=0`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("other chat affected: %d %v", count, err)
	}
	if _, err := revokeIrisAwards(database, 1, 11, 5, 8, "user_id=?", []any{int64(20)}, now); err == nil {
		t.Fatal("already revoked medal accepted")
	}
}

func TestIrisAwardInputFormats(t *testing.T) {
	irisUseTestDB(t)
	now := time.Now()
	msg := &telego.Message{Chat: telego.Chat{ID: 1}, ReplyToMessage: &telego.Message{From: &telego.User{ID: 20}}}
	for _, text := range []string{"наградить 2 20\nЗа вклад", "наградить 2 20 За вклад", "наградить 2 За вклад", "наградить 2 удалить через 1 день За вклад", "наградить 2 20 удалить через 1 день\nЗа вклад"} {
		id, degree, desc, expires, err := parseIrisAwardInput(msg, text, now)
		if err != nil || id != 20 || degree != 2 || desc != "За вклад" || (expires > 0) != strings.Contains(text, "удалить через") {
			t.Errorf("%q => %d %d %q %d %v", text, id, degree, desc, expires, err)
		}
	}
	for _, text := range []string{"наградить 2 20", "наградить 2 20\n ", "наградить 2 20 удалить через 0 дней\nЗа вклад", "наградить 2 20 удалить через 1 день"} {
		if _, _, _, _, err := parseIrisAwardInput(msg, text, now); err == nil {
			t.Errorf("invalid award accepted: %q", text)
		}
	}
}

func TestIrisAwardersConcurrentLimit(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	var wg sync.WaitGroup
	var successes atomic.Int64
	for i := int64(1); i <= 16; i++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			if err := setIrisAwarder(database, 1, id, 100, 4); err == nil {
				successes.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if successes.Load() != 10 {
		t.Fatalf("appointed=%d", successes.Load())
	}
	if err := setIrisAwarder(database, 2, 1, 100, 8); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awarder_log WHERE chat_id=1`).Scan(&count); err != nil || count != 10 {
		t.Fatalf("audit=%d err=%v", count, err)
	}
	if err := setIrisAwarder(database, 1, 17, 100, 9); err == nil {
		t.Fatal("invalid degree accepted")
	}
}

func TestIrisAwardsCommandsAndExpiration(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank,username) VALUES (10,-100123,5,'admin'),(20,-100123,0,'user'),(30,-100123,0,'awarder')`); err != nil {
		t.Fatal(err)
	}
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	send := func(user int64, text string) {
		t.Helper()
		if !dispatchIrisText(bot, &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: user}, Text: text}, text) {
			t.Fatalf("not routed %q", text)
		}
	}
	send(30, "наградить 1 @user\nUnprivileged")
	send(10, "+награждающий 3 @awarder")
	send(30, "наградить 4 @user\nToo high")
	send(30, "наградить 3 @user удалить через 2 дня\n<Отличный вклад> & помощь")
	send(10, "наградить 8 @user\nOwner award")
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("award permissions: %d %v texts=%v", count, err, api.Texts)
	}
	var id int64
	var expires int64
	if err := database.QueryRow(`SELECT id,expires_at FROM iris_awards WHERE admin_id=30`).Scan(&id, &expires); err != nil || expires < time.Now().Add(47*time.Hour).Unix() {
		t.Fatalf("expiration=%d err=%v", expires, err)
	}
	send(30, fmt.Sprintf("-награда %d @user", id))
	send(30, "снять все награды @user")
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards WHERE revoked_at=0`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("revocation permissions %d %v", count, err)
	}
	for _, text := range []string{"кто награждающий", "награды @user", "мои награды страница 2"} {
		send(10, text)
	}
	if _, err := database.Exec(`UPDATE iris_awards SET expires_at=? WHERE revoked_at=0`, time.Now().Add(-time.Second).Unix()); err != nil {
		t.Fatal(err)
	}
	send(20, "мои награды")
	if last := api.Texts[len(api.Texts)-1]; strings.Contains(last, "Owner award") {
		t.Fatal("expired award still visible")
	}
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	send(10, "-награждающий @awarder")
	send(30, "наградить @user\nNo appointment")
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_awards`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("removed appointment retained rights: %d %v", count, err)
	}
}
