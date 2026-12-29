package openiris

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func TestIrisCleanupPlansScopeAndLimits(t *testing.T) {
	database := irisUseTestDB(t)
	now := time.Now()
	seed := func(chat int64, id, thread int, age time.Duration) {
		t.Helper()
		if err := indexIrisMessage(&telego.Message{Chat: telego.Chat{ID: chat}, MessageID: id, MessageThreadID: thread, Date: now.Add(-age).Unix()}, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []int{1, 4, 7, 8} {
		seed(1, id, 10, time.Hour)
	}
	seed(1, 9, 11, time.Hour)
	seed(2, 9, 10, time.Hour)
	seed(1, 6, 10, 49*time.Hour)
	msg := &telego.Message{Chat: telego.Chat{ID: 1}, MessageID: 10, MessageThreadID: 10, From: &telego.User{ID: 100}, ReplyToMessage: &telego.Message{Chat: telego.Chat{ID: 1}, MessageID: 4, MessageThreadID: 10, Date: now.Add(-time.Hour).Unix()}}
	for _, tc := range []struct {
		text        string
		ids         []int
		mass, quiet bool
	}{
		{"-смс 2", []int{8, 7, 10}, true, false}, {"-смс", []int{4, 10}, false, false}, {"пург", []int{7, 8, 10}, true, false}, {"пург 1 тихо", []int{7, 10}, true, true}, {"-смс 100 тихо", []int{8, 7, 4, 1, 10}, true, true},
	} {
		plan, err := planIrisCleanup(database, msg, tc.text, now)
		if err != nil || !reflect.DeepEqual(plan.IDs, tc.ids) || plan.Mass != tc.mass || plan.Quiet != tc.quiet {
			t.Errorf("%q: %+v err=%v", tc.text, plan, err)
		}
	}
	for _, text := range []string{"-смс 0", "-смс -1", "-смс 101", "-смс 1 garbage", "-смс 2\n100", "пург 1 2"} {
		if _, err := planIrisCleanup(database, msg, text, now); err == nil {
			t.Errorf("invalid request accepted: %q", text)
		}
	}
	msg.ReplyToMessage.MessageThreadID = 11
	if _, err := planIrisCleanup(database, msg, "пург", now); err == nil {
		t.Fatal("cross-topic anchor accepted")
	}
	msg.ReplyToMessage.MessageThreadID = 10
	msg.ReplyToMessage.Date = now.Add(-48 * time.Hour).Unix()
	if _, err := planIrisCleanup(database, msg, "-смс", now); err == nil {
		t.Fatal("48h-old reply accepted")
	}
	msg.MessageID = 200
	msg.ReplyToMessage.MessageID = 1
	for id := 20; id < 121; id++ {
		seed(1, id, 10, time.Hour)
	}
	if _, err := planIrisCleanup(database, msg, "пург", now); err == nil {
		t.Fatal("unbounded purge silently truncated")
	}
	if plan, err := planIrisCleanup(database, msg, "пург 100", now); err != nil || len(plan.IDs) != 101 {
		t.Fatalf("bounded purge: %d %v", len(plan.IDs), err)
	}
}

func TestIrisCleanupClaimIsAtomicAndPersistent(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	now := time.Now()
	var wg sync.WaitGroup
	var successes atomic.Int64
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			if _, err := claimIrisCleanup(database, 1, 10, 100+id, 3, now); err == nil {
				successes.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("concurrent claims=%d", successes.Load())
	}
	var id int
	if err := database.QueryRow(`SELECT command_message_id FROM iris_cleanup_runs WHERE chat_id=1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	if _, err := claimIrisCleanup(database, 1, 10, id, 3, now.Add(4*time.Minute)); err == nil {
		t.Fatal("duplicate command replayed after cooldown")
	}
	if _, err := claimIrisCleanup(database, 1, 10, 500, 3, now.Add(3*time.Minute)); err != nil {
		t.Fatal("cooldown not released:", err)
	}
	if _, err := claimIrisCleanup(database, 2, 10, 100, 3, now); err != nil {
		t.Fatal("other chat cooldown affected:", err)
	}
}

func TestIrisCleanupAPIAndFailure(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "api-error"}[failure], func(t *testing.T) {
			database := irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			now := time.Now()
			if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,-100123,5),(20,-100123,0)`); err != nil {
				t.Fatal(err)
			}
			for id := 1; id <= 4; id++ {
				if err := indexIrisMessage(&telego.Message{Chat: telego.Chat{ID: -100123}, MessageID: id, Date: now.Unix()}, now); err != nil {
					t.Fatal(err)
				}
			}
			api := &irisAutomationAPI{Status: map[int64]string{999: "administrator"}}
			if failure {
				api.Fail = "deleteMessages"
			}
			bot := irisAutomationBot(t, api)
			msg := &telego.Message{Chat: telego.Chat{ID: -100123}, MessageID: 10, From: &telego.User{ID: 20}}
			dispatchIrisText(bot, msg, "-смс 3")
			if api.Calls["deleteMessages"] != 0 {
				t.Fatal("unauthorized user deleted messages")
			}
			msg.From.ID = 10
			err := handleIrisCleanup(bot, msg, "-смс 3 тихо")
			if (err != nil) != failure {
				t.Fatalf("err=%v failure=%t", err, failure)
			}
			if len(api.Batches) != 1 || !reflect.DeepEqual(api.Batches[0], []int{4, 3, 2, 10}) {
				t.Fatalf("wrong batch: %v", api.Batches)
			}
			var status string
			if err := database.QueryRow(`SELECT status FROM iris_cleanup_runs`).Scan(&status); err != nil || (status == "failed") != failure {
				t.Fatalf("status=%q err=%v", status, err)
			}
			if err := handleIrisCleanup(bot, msg, "-смс 3"); err == nil || api.Calls["deleteMessages"] != 1 {
				t.Fatal("failed cleanup automatically retried or cooldown ignored")
			}
		})
	}
}
