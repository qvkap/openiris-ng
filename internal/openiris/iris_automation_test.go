package openiris

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"sync"
	"testing"

	"github.com/mymmrac/telego"
)

func irisUseTestConfig(t *testing.T, configure func(*appConfig)) {
	t.Helper()
	appCfgMu.Lock()
	old := appCfg
	appCfg = defaultAppConfig()
	if configure != nil {
		configure(&appCfg)
	}
	appCfgMu.Unlock()
	t.Cleanup(func() { appCfgMu.Lock(); appCfg = old; appCfgMu.Unlock() })
}

type irisAutomationAPI struct {
	mu      sync.Mutex
	Status  map[int64]string
	Fail    string
	Calls   map[string]int
	Texts   []string
	Batches [][]int
}

func irisAutomationBot(t *testing.T, api *irisAutomationAPI) *telego.Bot {
	t.Helper()
	api.Calls = map[string]int{}
	return irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		method := path.Base(r.URL.Path)
		var input struct {
			UserID int64  `json:"user_id"`
			Text   string `json:"text"`
			IDs    []int  `json:"message_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil && method != "getMe" {
			t.Errorf("%s: %v", method, err)
		}
		api.mu.Lock()
		defer api.mu.Unlock()
		api.Calls[method]++
		if input.Text != "" {
			api.Texts = append(api.Texts, input.Text)
		}
		if method == "deleteMessages" {
			api.Batches = append(api.Batches, input.IDs)
		}
		if method == api.Fail {
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"test failure"}`)
			return
		}
		switch method {
		case "getMe":
			fmt.Fprint(w, `{"ok":true,"result":{"id":999,"is_bot":true,"first_name":"Bot","username":"test_bot"}}`)
		case "getChatMember":
			status := api.Status[input.UserID]
			if status == "" {
				status = "member"
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"status":%q,"user":{"id":%d,"is_bot":false,"first_name":"User"},"is_member":true,"can_delete_messages":true,"can_be_edited":false,"is_anonymous":false}}`, status, input.UserID)
		case "sendMessage":
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":500,"chat":{"id":-100123,"type":"supergroup"}}}`)
		default:
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		}
	})
}
