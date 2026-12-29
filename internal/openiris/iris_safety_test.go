package openiris

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mymmrac/telego"
)

func TestIrisSafetyFlagsPersistAndAudit(t *testing.T) {
	database := irisUseTestDB(t)
	if err := setIrisSafetyFlag(database, 1, 20, 10, "scam", "", true); err == nil {
		t.Fatal("missing reason accepted")
	}
	if err := setIrisSafetyFlag(database, 1, 20, 10, "unknown", "reason", true); err == nil {
		t.Fatal("unknown kind")
	}
	if err := setIrisSafetyFlag(database, 1, 20, 10, "scam", "reason", true); err != nil {
		t.Fatal(err)
	}
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	if reason, err := irisSafetyReason(1, 20, "scam"); err != nil || reason != "reason" {
		t.Fatalf("flag lost: %q %v", reason, err)
	}
	if reason, err := irisSafetyReason(2, 20, "scam"); err != nil || reason != "" {
		t.Fatal("cross-chat flag leaked")
	}
	if err := setIrisSafetyFlag(database, 1, 20, 10, "scam", "", false); err != nil {
		t.Fatal(err)
	}
	if reason, err := irisSafetyReason(1, 20, "scam"); err != nil || reason != "" {
		t.Fatal("flag not removed")
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_safety_log WHERE chat_id=1`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("audit lost: %d %v", count, err)
	}
}

func TestIrisAntispamEnforcement(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		enabled      bool
		rank         int
		banOK        bool
		wantBans     int64
		blocked      bool
	}{
		{"member", "member", true, 0, true, 1, true},
		{"telegram-admin", "administrator", true, 0, true, 0, false},
		{"creator", "creator", true, 0, true, 0, false},
		{"local-moderator", "member", true, 1, true, 0, false},
		{"disabled", "member", false, 0, true, 0, false},
		{"api-error", "member", true, 0, false, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := irisUseTestDB(t)
			if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (20,-100123,?)`, tc.rank); err != nil {
				t.Fatal(err)
			}
			if !tc.enabled {
				if _, err := database.Exec(`INSERT INTO iris_defaults VALUES (-100123,'antispam','false')`); err != nil {
					t.Fatal(err)
				}
			}
			if err := setIrisSafetyFlag(database, -100123, 20, 10, "spam", "local spam report", true); err != nil {
				t.Fatal(err)
			}
			var bans atomic.Int64
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/getChatMember"):
					fmt.Fprintf(w, `{"ok":true,"result":{"status":%q,"user":{"id":20,"is_bot":false,"first_name":"User"},"can_be_edited":false,"is_anonymous":false}}`, tc.status)
				case strings.HasSuffix(r.URL.Path, "/banChatMember"):
					bans.Add(1)
					if tc.banOK {
						fmt.Fprint(w, `{"ok":true,"result":true}`)
					} else {
						fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"not enough rights"}`)
					}
				default:
					fmt.Fprint(w, `{"ok":true,"result":{"message_id":1,"chat":{"id":-100123,"type":"supergroup"}}}`)
				}
			})
			blocked := enforceIrisAntispam(bot, telego.Chat{ID: -100123}, &telego.User{ID: 20, FirstName: "User"})
			if blocked != tc.blocked || bans.Load() != tc.wantBans {
				t.Fatalf("blocked=%t bans=%d", blocked, bans.Load())
			}
			var count int
			if err := database.QueryRow(`SELECT COUNT(*) FROM moderation_actions WHERE status='active'`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.wantBans > 0 && tc.banOK {
				want = 1
			}
			if count != want {
				t.Fatalf("local ban history=%d want %d", count, want)
			}
		})
	}
}

func TestIrisSafetyCannotFlagTelegramAdmin(t *testing.T) {
	database := irisUseTestDB(t)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,rank) VALUES (10,1,5)`); err != nil {
		t.Fatal(err)
	}
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true,"result":{"status":"administrator","user":{"id":20,"is_bot":false,"first_name":"Admin"},"can_be_edited":false,"is_anonymous":false}}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: 1}, From: &telego.User{ID: 10}}
	if err := handleIrisSafety(bot, msg, "+спам 20\nreason", "safety_manage"); err == nil {
		t.Fatal("Telegram admin was flagged")
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM iris_safety_flags`).Scan(&count); err != nil || count != 0 {
		t.Fatal("unauthorized flag saved")
	}
}
