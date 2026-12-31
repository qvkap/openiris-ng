package openiris

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mymmrac/telego"
)

func irisSeedMoney(t *testing.T, database *sql.DB, chatID, userID, coins, gold int64) {
	t.Helper()
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,balance) VALUES (?,?,?)`, userID, chatID, coins); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO iris_assets(chat_id,user_id,gold) VALUES (?,?,?)`, chatID, userID, gold); err != nil {
		t.Fatal(err)
	}
}

func irisAssertMoney(t *testing.T, database *sql.DB, chatID, userID, wantCoins, wantGold int64) {
	t.Helper()
	var coins, gold int64
	if err := database.QueryRow(`SELECT COALESCE(balance,0) FROM users WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&coins); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT gold FROM iris_assets WHERE chat_id=? AND user_id=?`, chatID, userID).Scan(&gold); err != nil {
		t.Fatal(err)
	}
	if coins != wantCoins || gold != wantGold {
		t.Fatalf("chat=%d user=%d coins/gold=%d/%d want %d/%d", chatID, userID, coins, gold, wantCoins, wantGold)
	}
}

func TestIrisTransfersAtomicAndIsolated(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 100, 10)
	irisSeedMoney(t, database, 1, 20, 0, 0)
	irisSeedMoney(t, database, 2, 10, 200, 20)
	if err := transferIrisMoney(database, 1, 10, 20, 40, "coins"); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 3, "gold"); err != nil {
		t.Fatal(err)
	}
	irisAssertMoney(t, database, 1, 10, 60, 7)
	irisAssertMoney(t, database, 1, 20, 40, 3)
	irisAssertMoney(t, database, 2, 10, 200, 20)
	for _, amount := range []int64{-1, 0, 61, irisMaxAmount + 1} {
		if err := transferIrisMoney(database, 1, 10, 20, amount, "coins"); err == nil {
			t.Fatalf("accepted amount %d", amount)
		}
	}
	if err := transferIrisMoney(database, 1, 10, 10, 1, "coins"); err == nil {
		t.Fatal("self transfer")
	}
	if _, err := database.Exec(`UPDATE users SET balance=? WHERE chat_id=1 AND user_id=20`, irisMaxBalance); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 1, "coins"); err == nil {
		t.Fatal("recipient overflow accepted")
	}
	irisAssertMoney(t, database, 1, 10, 60, 7)
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_ledger`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("failed transaction leaked ledger: %d %v", count, err)
	}
}

func TestIrisConcurrentSpending(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	irisSeedMoney(t, database, 1, 10, 100, 0)
	irisSeedMoney(t, database, 1, 20, 0, 0)
	var wg sync.WaitGroup
	errors := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errors <- transferIrisMoney(database, 1, 10, 20, 10, "coins") }()
	}
	wg.Wait()
	close(errors)
	success := 0
	for err := range errors {
		if err == nil {
			success++
		}
	}
	if success != 10 {
		t.Fatalf("successful transfers=%d want 10", success)
	}
	irisAssertMoney(t, database, 1, 10, 0, 0)
	irisAssertMoney(t, database, 1, 20, 100, 0)
}

func TestIrisTransferPoliciesAndScam(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 100, 0)
	irisSeedMoney(t, database, 1, 20, 0, 0)
	if _, err := database.Exec(`INSERT INTO iris_transfer_rules VALUES (1,20,0,0)`); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 10, "coins"); err == nil {
		t.Fatal("default block bypassed")
	}
	if _, err := database.Exec(`INSERT INTO iris_transfer_rules VALUES (1,20,10,1)`); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 10, "coins"); err != nil {
		t.Fatal(err)
	}
	if err := setIrisSafetyFlag(database, 1, 20, 99, "scam", "Local report", true); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 10, "coins"); err == nil {
		t.Fatal("scam recipient bypassed")
	}
	if err := transferIrisMoney(database, 1, 20, 10, 1, "coins"); err == nil {
		t.Fatal("scam sender bypassed")
	}
	if err := setIrisSafetyFlag(database, 1, 20, 99, "scam", "", false); err != nil {
		t.Fatal(err)
	}
	if err := transferIrisMoney(database, 1, 10, 20, 10, "coins"); err != nil {
		t.Fatal(err)
	}
}

func TestIrisCheckEscrowAndAuthorization(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 100, 0)
	irisSeedMoney(t, database, 1, 20, 0, 0)
	irisSeedMoney(t, database, 1, 30, 0, 0)
	id, code, err := createIrisCheck(database, 1, 10, 20, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 48 {
		t.Fatal("weak or missing code")
	}
	var stored string
	if err := database.QueryRow(`SELECT code_hash FROM iris_checks WHERE id=?`, id).Scan(&stored); err != nil || stored == code {
		t.Fatalf("bearer code stored plaintext: %v", err)
	}
	irisAssertMoney(t, database, 1, 10, 40, 0)
	for _, attempt := range []struct {
		chat, user int64
		ref        string
		cancel     bool
	}{
		{1, 30, code, false}, {2, 20, code, false}, {1, 20, strconv.FormatInt(id, 10), false}, {1, 20, code, true}, {1, 20, strings.ToUpper(code), false},
	} {
		if err := finishIrisCheck(database, attempt.chat, attempt.user, attempt.ref, attempt.cancel); err == nil {
			t.Fatal("unauthorized cheque operation accepted")
		}
	}
	if err := finishIrisCheck(database, 1, 20, code, false); err != nil {
		t.Fatal(err)
	}
	if err := finishIrisCheck(database, 1, 20, code, false); err == nil {
		t.Fatal("double redemption")
	}
	if err := finishIrisCheck(database, 1, 10, strconv.FormatInt(id, 10), true); err == nil {
		t.Fatal("cancel after claim")
	}
	irisAssertMoney(t, database, 1, 20, 60, 0)
	id, _, err = createIrisCheck(database, 1, 10, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if err := setIrisSafetyFlag(database, 1, 10, 99, "scam", "flag after creation", true); err != nil {
		t.Fatal(err)
	}
	if err := finishIrisCheck(database, 1, 10, strconv.FormatInt(id, 10), true); err != nil {
		t.Fatal("flag must not prevent cancellation", err)
	}
	irisAssertMoney(t, database, 1, 10, 40, 0)
}

func TestIrisCheckConcurrentClaimCancel(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	irisSeedMoney(t, database, 1, 10, 100, 0)
	irisSeedMoney(t, database, 1, 20, 0, 0)
	id, code, err := createIrisCheck(database, 1, 10, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errors := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				errors <- finishIrisCheck(database, 1, 20, code, false)
			} else {
				errors <- finishIrisCheck(database, 1, 10, strconv.FormatInt(id, 10), true)
			}
		}(i)
	}
	wg.Wait()
	close(errors)
	success := 0
	for err := range errors {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatalf("successful cheque operations=%d", success)
	}
	var sum int64
	if err := database.QueryRow(`SELECT SUM(balance) FROM users WHERE chat_id=1`).Scan(&sum); err != nil || sum != 100 {
		t.Fatalf("conservation failed: %d %v", sum, err)
	}
}

func TestIrisExchangePriceTimeAndRefund(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 1000, 0)
	irisSeedMoney(t, database, 1, 20, 0, 10)
	irisSeedMoney(t, database, 1, 30, 0, 10)
	first, err := placeIrisOrder(database, 1, 20, "sell", 5, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := placeIrisOrder(database, 1, 30, "sell", 5, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	buy, err := placeIrisOrder(database, 1, 10, "buy", 8, 12, false)
	if err != nil {
		t.Fatal(err)
	}
	if buy.Filled != 8 || buy.Remaining != 0 || buy.Cost != 80 {
		t.Fatalf("unexpected trade %+v", buy)
	}
	irisAssertMoney(t, database, 1, 10, 920, 8)
	irisAssertMoney(t, database, 1, 20, 50, 5)
	irisAssertMoney(t, database, 1, 30, 30, 5)
	var remaining int64
	if err := database.QueryRow(`SELECT remaining FROM iris_orders WHERE id=?`, first.ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("time priority failed", err)
	}
	if err := cancelIrisOrder(database, 1, 20, second.ID); err == nil {
		t.Fatal("cancel someone else's order")
	}
	if err := cancelIrisOrder(database, 2, 30, second.ID); err == nil {
		t.Fatal("cross-chat cancellation")
	}
	if err := cancelIrisOrder(database, 1, 30, second.ID); err != nil {
		t.Fatal(err)
	}
	irisAssertMoney(t, database, 1, 30, 30, 7)
	if err := cancelIrisOrder(database, 1, 30, second.ID); err == nil {
		t.Fatal("double refund")
	}
}

func TestIrisExchangeMarketRollbackAndMakerPrice(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 1000, 0)
	irisSeedMoney(t, database, 1, 20, 0, 10)
	buy, err := placeIrisOrder(database, 1, 10, "buy", 5, 12, false)
	if err != nil {
		t.Fatal(err)
	}
	irisAssertMoney(t, database, 1, 10, 940, 0)
	if _, err := placeIrisOrder(database, 1, 20, "sell", 6, 0, true); err == nil {
		t.Fatal("partial market fill allowed")
	}
	irisAssertMoney(t, database, 1, 10, 940, 0)
	irisAssertMoney(t, database, 1, 20, 0, 10)
	var trades int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_trades`).Scan(&trades); err != nil || trades != 0 {
		t.Fatal("failed order left trades")
	}
	sell, err := placeIrisOrder(database, 1, 20, "sell", 3, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if sell.Cost != 36 || sell.Filled != 3 {
		t.Fatalf("resting price not respected %+v", sell)
	}
	irisAssertMoney(t, database, 1, 10, 940, 3)
	irisAssertMoney(t, database, 1, 20, 36, 7)
	if err := cancelIrisOrder(database, 1, 10, buy.ID); err != nil {
		t.Fatal(err)
	}
	irisAssertMoney(t, database, 1, 10, 964, 3)
}

func TestIrisExchangeSelfTradeScamAndPolicies(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, 1, 10, 100, 10)
	irisSeedMoney(t, database, 1, 20, 100, 10)
	sell, err := placeIrisOrder(database, 1, 10, "sell", 5, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := placeIrisOrder(database, 1, 10, "buy", 1, 0, true); err == nil {
		t.Fatal("self market trade")
	}
	if _, err := database.Exec(`INSERT INTO iris_transfer_rules VALUES (1,10,20,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := placeIrisOrder(database, 1, 20, "buy", 1, 0, true); err == nil {
		t.Fatal("exchange bypassed transfer rule")
	}
	if _, err := database.Exec(`DELETE FROM iris_transfer_rules`); err != nil {
		t.Fatal(err)
	}
	if err := setIrisSafetyFlag(database, 1, 10, 99, "scam", "flagged maker", true); err != nil {
		t.Fatal(err)
	}
	if _, err := placeIrisOrder(database, 1, 20, "buy", 1, 0, true); err == nil {
		t.Fatal("scam maker matched")
	}
	if _, err := placeIrisOrder(database, 1, 10, "buy", 1, 1, false); err == nil {
		t.Fatal("scam taker accepted")
	}
	if err := cancelIrisOrder(database, 1, 10, sell.ID); err != nil {
		t.Fatal("flag blocked refund", err)
	}
	irisAssertMoney(t, database, 1, 10, 100, 10)
	if _, err := placeIrisOrder(database, 1, 20, "buy", irisMaxAmount, 2, false); err == nil {
		t.Fatal("overflow notional")
	}
}

func TestIrisConcurrentExchangeConservation(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	irisSeedMoney(t, database, 1, 10, 0, 10)
	if _, err := placeIrisOrder(database, 1, 10, "sell", 10, 5, false); err != nil {
		t.Fatal(err)
	}
	for i := int64(20); i < 40; i++ {
		irisSeedMoney(t, database, 1, i, 10, 0)
	}
	var wg sync.WaitGroup
	results := make(chan error, 20)
	for i := int64(20); i < 40; i++ {
		wg.Add(1)
		go func(userID int64) {
			defer wg.Done()
			_, err := placeIrisOrder(database, 1, userID, "buy", 1, 0, true)
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 10 {
		t.Fatalf("fills=%d want 10", success)
	}
	var coins, gold int64
	if err := database.QueryRow(`SELECT SUM(balance) FROM users`).Scan(&coins); err != nil || coins != 200 {
		t.Fatalf("coins=%d %v", coins, err)
	}
	if err := database.QueryRow(`SELECT SUM(gold) FROM iris_assets`).Scan(&gold); err != nil || gold != 10 {
		t.Fatalf("gold=%d %v", gold, err)
	}
}

func TestIrisPrivateFinancialRoutingAndCodePrivacy(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, -100123, 10, 100, 0)
	oldAllowed := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = oldAllowed })
	var mu sync.Mutex
	var messages []struct {
		ChatID int64  `json:"chat_id"`
		Text   string `json:"text"`
	}
	memberStatus := "member"
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getChatMember") {
			mu.Lock()
			status := memberStatus
			mu.Unlock()
			fmt.Fprintf(w, `{"ok":true,"result":{"status":%q,"user":{"id":10,"is_bot":false,"first_name":"User"}}}`, status)
			return
		}
		var params struct {
			ChatID int64  `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		mu.Lock()
		messages = append(messages, params)
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":10,"type":"private"}}}`)
	})
	user := &telego.User{ID: 10}
	group := &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: user, Text: "создать чек 50"}
	dispatchIrisText(bot, group, group.Text)
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_checks`).Scan(&count); err != nil || count != 0 {
		t.Fatal("group cheque was created", err)
	}
	private := &telego.Message{Chat: telego.Chat{ID: 10, Type: telego.ChatTypePrivate}, From: user, Text: "создать чек 50"}
	handleMessage(bot, telego.Update{Message: private})
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_checks`).Scan(&count); err != nil || count != 1 {
		t.Fatal("private cheque not created", err)
	}
	mu.Lock()
	memberStatus = "left"
	mu.Unlock()
	handleMessage(bot, telego.Update{Message: private})
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_checks`).Scan(&count); err != nil || count != 1 {
		t.Fatal("nonmember created cheque", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, message := range messages {
		if strings.Contains(message.Text, "<code>") && message.ChatID != 10 {
			t.Fatal("secret code leaked to group")
		}
	}
}

func TestIrisExchangeRandomConservation(t *testing.T) {
	database := irisUseTestDB(t)
	for id := int64(1); id <= 8; id++ {
		irisSeedMoney(t, database, 1, id, 1000, 100)
	}
	rng := rand.New(rand.NewSource(29122026))
	for step := 0; step < 200; step++ {
		userID := int64(1 + rng.Intn(8))
		side := "buy"
		if rng.Intn(2) == 0 {
			side = "sell"
		}
		if rng.Intn(5) == 0 {
			var id int64
			if err := database.QueryRow(`SELECT id FROM iris_orders WHERE chat_id=1 AND user_id=? AND status='open' ORDER BY id LIMIT 1`, userID).Scan(&id); err == nil {
				if err := cancelIrisOrder(database, 1, userID, id); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			_, _ = placeIrisOrder(database, 1, userID, side, int64(1+rng.Intn(20)), int64(1+rng.Intn(20)), rng.Intn(4) == 0)
		}
		var coins, gold int64
		if err := database.QueryRow(`SELECT (SELECT SUM(balance) FROM users WHERE chat_id=1)+COALESCE(SUM(CASE WHEN side='buy' THEN remaining*price ELSE 0 END),0),(SELECT SUM(gold) FROM iris_assets WHERE chat_id=1)+COALESCE(SUM(CASE WHEN side='sell' THEN remaining ELSE 0 END),0) FROM iris_orders WHERE chat_id=1 AND status='open'`).Scan(&coins, &gold); err != nil {
			t.Fatal(err)
		}
		if coins != 8000 || gold != 800 {
			t.Fatalf("step %d: coins=%d gold=%d", step, coins, gold)
		}
	}
}

func TestIrisCheckDeliveryFailureRefunds(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, -100123, 10, 100, 0)
	oldAllowed := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = oldAllowed })
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"bot was blocked"}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: 10, Type: telego.ChatTypePrivate}, From: &telego.User{ID: 10}}
	if err := handleIrisEconomy(bot, msg, "создать чек 50", "checks"); err == nil {
		t.Fatal("delivery failure hidden")
	}
	irisAssertMoney(t, database, -100123, 10, 100, 0)
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_checks WHERE status='pending'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed delivery left escrow", err)
	}
}

func TestIrisAlternativeCommandCatalog(t *testing.T) {
	for text, want := range map[string]string{
		"+Ирис антиспам": "safety_manage", "-Ирис спам": "safety_manage", "+спам 20\nreason": "safety_manage", "-скам 20": "safety_manage", "проверить спам": "safety_view", "лог безопасности 2": "safety_view",
		"мешок": "wallet", "баланс": "wallet", "история ирисок": "wallet", "передать 20 42": "transfers", "разрешить переводы всем": "transfers", "+чек 10": "checks", "+именной чек 20 42": "checks", "активировать чек ABC": "checks", "мои чеки": "checks", "биржа": "exchange", "биржа выпуск 1 20": "gold_issue",
	} {
		key := irisExtensionKey(normalizeIrisCommand(text, ""))
		if key != want {
			t.Errorf("%q got %q want %q", text, key, want)
		}
		if _, ok := commandCatalogByKey[key]; !ok {
			t.Errorf("unregistered %q", key)
		}
	}
	for _, text := range []string{"передатчик", "биржевой", "чековый", "антиспамный"} {
		if key := irisExtensionKey(text); key != "" {
			t.Errorf("false positive %q: %q", text, key)
		}
	}
	for _, input := range []string{"0", "-1", "1.5", "1e3", "+10", "9223372036854775807", strings.Repeat("9", 100)} {
		if _, err := irisAmount(input); err == nil {
			t.Errorf("amount accepted %q", input)
		}
	}
}

func TestIrisEconomyCommandRoundTrip(t *testing.T) {
	database := irisUseTestDB(t)
	irisSeedMoney(t, database, -100123, 10, 1000, 0)
	irisSeedMoney(t, database, -100123, 20, 0, 0)
	if _, err := database.Exec(`UPDATE users SET rank=5 WHERE user_id=10`); err != nil {
		t.Fatal(err)
	}
	var photos atomic.Int64
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/getChatMember") {
			var params struct {
				UserID int64 `json:"user_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				t.Error(err)
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"status":"member","user":{"id":%d,"is_bot":false,"first_name":"User"}}}`, params.UserID)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			photos.Add(1)
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-100123,"type":"supergroup"}}}`)
	})
	send := func(userID int64, text string) {
		t.Helper()
		msg := &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: userID}, Text: text}
		if !dispatchIrisText(bot, msg, text) {
			t.Fatalf("not routed %q", text)
		}
	}
	send(10, "биржа выпуск 100 20")
	irisAssertMoney(t, database, -100123, 20, 0, 100)
	send(20, "биржа продать 5 10")
	send(10, "биржа купить по рынку 3")
	send(10, "передать 5 20")
	irisAssertMoney(t, database, -100123, 10, 965, 3)
	irisAssertMoney(t, database, -100123, 20, 35, 95)
	for _, text := range []string{"биржа", "биржа мои заявки", "биржа мои заявки 2", "биржа клава", "мешок", "история ирисок", "мои чеки 2", "биржа график 7", "запретить переводы всем", "разрешить переводы 20", "разрешить переводы всем"} {
		send(10, text)
	}
	if photos.Load() != 1 {
		t.Fatalf("chart not sent: %d", photos.Load())
	}
	msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 20}}
	if err := handleIrisExchange(bot, msg, "биржа выпуск 1 20", "gold_issue"); err == nil {
		t.Fatal("unprivileged mint accepted")
	}
	irisAssertMoney(t, database, -100123, 20, 35, 95)
}

func TestIrisConcurrentFarmTopics(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	irisSeedMoney(t, database, -100123, 10, 0, 0)
	type message struct {
		Thread int    `json:"message_thread_id"`
		Text   string `json:"text"`
	}
	sent := make(chan message, 4)
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		var out message
		if err := json.NewDecoder(r.Body).Decode(&out); err != nil {
			t.Error(err)
		}
		sent <- out
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":2}}`)
	})
	for i, tc := range []struct {
		cmd   string
		topic int
		want  string
	}{{"ферма", 9, "Итого заработано"}, {"фарма", 14, "отдыхает"}, {"ферама", 0, "отдыхает"}, {"ферма", 17, "отключена"}} {
		if i == 3 {
			appCfgMu.Lock()
			appCfg.CommandSettings["farm"] = commandSettingConfig{Enabled: false}
			appCfgMu.Unlock()
		}
		m := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 10}, MessageThreadID: tc.topic, IsTopicMessage: tc.topic != 0}
		if tc.topic == 0 {
			m.MessageThreadID = 44
		}
		if !dispatchIrisText(bot, m, tc.cmd) {
			t.Fatal(tc.cmd)
		}
		select {
		case out := <-sent:
			if out.Thread != tc.topic || !strings.Contains(out.Text, tc.want) {
				t.Fatal(out)
			}
		default:
			t.Fatal("missing reply")
		}
	}
}

func TestIrisConcurrentFarmHarvest(t *testing.T) {
	database := irisUseTestDB(t)
	database.SetMaxOpenConns(8)
	irisSeedMoney(t, database, 1, 10, 0, 0)
	var successes atomic.Int64
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var params struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		if strings.Contains(params.Text, "Итого заработано") {
			successes.Add(1)
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":1,"type":"supergroup"}}}`)
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			handleFarm(bot, &telego.Message{Chat: telego.Chat{ID: 1}, From: &telego.User{ID: 10, FirstName: "User"}})
		}()
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("duplicate harvests=%d", successes.Load())
	}
	var coins int64
	if err := database.QueryRow(`SELECT balance FROM users WHERE chat_id=1 AND user_id=10`).Scan(&coins); err != nil || coins < 50 || coins > 200 {
		t.Fatalf("balance=%d err=%v", coins, err)
	}
}
