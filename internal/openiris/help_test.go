package openiris

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mymmrac/telego"
)

func TestIrisHelpCoversCommandCatalog(t *testing.T) {
	covered := map[string]bool{}
	names := map[string]bool{}
	for _, section := range irisHelpSections {
		if section.Name == "" || section.Title == "" || len(section.Entries) == 0 || names[section.Name] {
			t.Fatalf("invalid or duplicate help section: %+v", section)
		}
		names[section.Name] = true
		for _, entry := range section.Entries {
			if entry.Text == "" {
				t.Fatalf("empty help in %s", section.Name)
			}
			if entry.Key == "" {
				continue
			}
			if _, ok := commandCatalogByKey[entry.Key]; !ok {
				t.Errorf("help refers to nonexistent command %q", entry.Key)
			}
			covered[entry.Key] = true
		}
	}
	for _, command := range commandsCatalog {
		if !covered[command.Key] {
			t.Errorf("missing help for %s (%s)", command.Key, command.Title)
		}
	}
}

func TestIrisHelpMenuTopicsAndCurrentAccess(t *testing.T) {
	irisUseTestConfig(t, func(cfg *appConfig) {
		cfg.CommandSettings["ban"] = commandSettingConfig{Enabled: false, MinRank: 5}
		cfg.CommandSettings["mute"] = commandSettingConfig{Enabled: true, MinRank: 2}
	})
	menu := strings.Join(irisHelpTexts(1, "помощь"), "")
	for _, want := range []string{"помощь все", "помощь экономика", "помощь браки", "помощь кланы", "помощь кружки", "Не все функции Iris реализованы"} {
		if !strings.Contains(menu, want) {
			t.Errorf("menu missing %q", want)
		}
	}
	for i, section := range irisHelpSections {
		byName := irisHelpTexts(1, "помощь "+section.Name)
		byNumber := irisHelpTexts(1, fmt.Sprintf("помощь %d", i+1))
		if !reflect.DeepEqual(byName, byNumber) || !strings.Contains(strings.Join(byName, ""), section.Title) {
			t.Errorf("topic lookup mismatch: %s", section.Name)
		}
	}
	moderation := strings.Join(irisHelpTexts(1, "помощь модерация"), "")
	if !strings.Contains(moderation, "бан [период] {@user|ID} — бан; синонимы: ban, чс [ДК: отключено]") || !strings.Contains(moderation, "заткнуть [ДК: ранг 2+]") {
		t.Fatalf("stale access settings: %s", moderation)
	}
	if !reflect.DeepEqual(irisHelpTexts(1, "помощь ДК"), irisHelpTexts(1, "помощь доступ")) {
		t.Fatal("DK alias missing")
	}
	if !reflect.DeepEqual(irisHelpTexts(1, "помощь ферма"), irisHelpTexts(1, "помощь экономика")) {
		t.Fatal("farm alias missing")
	}
	if text := strings.Join(irisHelpTexts(1, "помощь неизвестно"), ""); !strings.Contains(text, "Неизвестный раздел") || !strings.Contains(text, "помощь кланы") {
		t.Fatal("unknown topic lacks navigation")
	}
	full := strings.Join(irisHelpTexts(1, "помощь всё"), "")
	for _, section := range irisHelpSections {
		if !strings.Contains(full, section.Title) {
			t.Errorf("full help omits %s", section.Title)
		}
	}
}

func TestIrisHelpSplittingPreservesUnicode(t *testing.T) {
	for _, text := range []string{"", "hello", strings.Repeat("😀я", 4000), strings.Repeat("строка 😀\n", 2000)} {
		chunks := splitIrisHelp(text)
		if strings.Join(chunks, "") != text {
			t.Fatal("splitting changed content")
		}
		for _, chunk := range chunks {
			if chunk == "" || !utf8.ValidString(chunk) || utf16Len(chunk) > 3500 {
				t.Fatalf("invalid chunk: utf16=%d", utf16Len(chunk))
			}
		}
	}
	irisUseTestConfig(t, nil)
	for _, text := range irisHelpTexts(1, "помощь все") {
		if utf16Len(text) > 3500 {
			t.Fatal("help exceeds Telegram limit")
		}
	}
}

func TestIrisHelpRoutingAndForumDelivery(t *testing.T) {
	irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	oldMe := meUser
	meUser = &telego.User{Username: "openiris"}
	t.Cleanup(func() { meUser = oldMe })
	var texts []string
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			t.Errorf("help called unexpected method %s", r.URL.Path)
		}
		var params struct {
			ChatID             int64                      `json:"chat_id"`
			MessageThreadID    int                        `json:"message_thread_id"`
			Text               string                     `json:"text"`
			ParseMode          string                     `json:"parse_mode"`
			LinkPreviewOptions *telego.LinkPreviewOptions `json:"link_preview_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		if params.MessageThreadID != 42 || params.ChatID != -100123 || params.ParseMode != "" || utf16Len(params.Text) > 3500 || params.LinkPreviewOptions == nil || !params.LinkPreviewOptions.IsDisabled {
			t.Errorf("bad help params: %+v", params)
		}
		texts = append(texts, params.Text)
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":500,"chat":{"id":-100123,"type":"supergroup"}}}`)
	})
	for _, text := range []string{"помощь", "/help@openiris браки", "Ирис помощь кланы", "!помощь кружки", "/помощь все"} {
		msg := &telego.Message{Chat: telego.Chat{ID: -100123}, From: &telego.User{ID: 20}, IsTopicMessage: true, MessageThreadID: 42, Text: text}
		before := len(texts)
		if !dispatchIrisText(bot, msg, text) || len(texts) == before {
			t.Fatalf("help was not delivered: %s", text)
		}
	}
}

func TestIrisHelpPermissionAndPrivateMembership(t *testing.T) {
	for _, tc := range []struct {
		name, status      string
		enabled, wantHelp bool
	}{
		{"member", "member", true, true}, {"departed", "left", true, false}, {"disabled", "member", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			irisUseTestDB(t)
			irisUseTestConfig(t, func(cfg *appConfig) {
				cfg.CommandSettings["help"] = commandSettingConfig{Enabled: tc.enabled, MinRank: 0}
			})
			api := &irisAutomationAPI{Status: map[int64]string{20: tc.status}}
			bot := irisAutomationBot(t, api)
			msg := &telego.Message{Chat: telego.Chat{ID: 20, Type: telego.ChatTypePrivate}, From: &telego.User{ID: 20}, Text: "/help чеки"}
			if !handleIrisPrivateEconomy(bot, msg) {
				t.Fatal("private help not handled")
			}
			help := strings.Contains(strings.Join(api.Texts, ""), "Обычные и именные чеки")
			if help != tc.wantHelp {
				t.Fatalf("private help=%t want=%t texts=%v", help, tc.wantHelp, api.Texts)
			}
			if handleIrisPrivateEconomy(bot, &telego.Message{Chat: msg.Chat, From: msg.From, Text: "бан 30"}) {
				t.Fatal("private help enabled arbitrary moderation")
			}
			if !tc.enabled {
				api.Texts = nil
				dispatchIrisText(bot, &telego.Message{Chat: telego.Chat{ID: -100123}, From: msg.From, Text: "помощь"}, "помощь")
				if strings.Contains(strings.Join(api.Texts, ""), "Помощь OpenIris") {
					t.Fatal("help bypassed DK in group")
				}
			}
		})
	}
}
