package openiris

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

const irisTestRankNames = " 1 и=<страж>;р=стража;д=стражу;т=стражем;мн=<стражи>\nранг и=звание;р=звания;д=званию;т=званием;мн=звания\nдолжность и=хранитель;р=хранителя;д=хранителю;т=хранителем;мн=хранители"

func TestIrisThemeInputAndRouting(t *testing.T) {
	for text, want := range map[string]string{
		"!Темы": "themes_view", "!темы графиков": "themes_view", "Модераторы названия": "themes_view",
		"!Темы 1": "themes", "модераторы названия\n" + irisTestRankNames: "themes",
		"+иконка модераторов 🛡️": "themes", "-иконка модераторов": "themes",
		"+админ иконка 👑": "themes", "-админ иконка": "themes", "+иконка хэллоуин": "themes",
		"+тема графиков 1": "themes", "темы графиков 1": "themes",
		"темыдругое": "", "модераторы названиядругое": "", "+админ иконкадругое": "roles_manage",
	} {
		if got := irisExtensionKey(normalizeIrisCommand(text, "")); got != want {
			t.Errorf("%q: key=%q want=%q", text, got, want)
		}
	}
	got, err := parseIrisRankNames(irisTestRankNames)
	if err != nil || got["1"].I != "<страж>" || got["ранг"].D != "званию" || len(got) != 3 {
		t.Fatalf("custom names: %+v %v", got, err)
	}
	for _, body := range []string{
		"", "1", "6 и=имя;р=имя;д=имя;т=имя;мн=имя", "01 и=имя;р=имя;д=имя;т=имя;мн=имя",
		"1 и=имя;р=имя;д=имя;т=имя", "1 и=имя;р=имя;д=имя;т=имя;мн=", "1 и=имя;р=имя;д=имя;т=имя;мн=имя;и=ещё",
		"1 и=имя;р=имя;д=имя;т=имя;ошибка=имя", irisTestRankNames + "\n" + irisTestRankNames,
		"1 и=" + strings.Repeat("😀", 33) + ";р=имя;д=имя;т=имя;мн=имя",
		"1 и=имя\u202e;р=имя;д=имя;т=имя;мн=имя", strings.Repeat("x", 3501),
	} {
		if _, err := parseIrisRankNames(body); err == nil {
			t.Errorf("invalid names accepted: %.90q", body)
		}
	}
	for _, icon := range []string{"🛡️", "👨‍👩‍👧‍👦", "🇷🇺", "👍🏽", "💀", "⭐️", "1️⃣", "#️⃣"} {
		if !irisValidThemeIcon(icon) {
			t.Errorf("emoji rejected: %s", icon)
		}
	}
	for _, icon := range []string{"", "hello", "<b>⭐</b>", "⭐\n", "\u200d", "\ufe0f", strings.Repeat("😀", 17)} {
		if irisValidThemeIcon(icon) {
			t.Errorf("invalid icon accepted: %q", icon)
		}
	}
}

func TestIrisThemesPersistenceIsolationAndAtomicity(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, func(cfg *appConfig) { cfg.Ranks[1] = "Конфигурация" })
	if got := irisRankTitle(1, 1); got != "Конфигурация" {
		t.Fatal(got)
	}
	names, err := parseIrisRankNames(irisTestRankNames)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveIrisRankNames(database, 1, names, false); err != nil {
		t.Fatal(err)
	}
	if err := saveIrisThemeSetting(1, "icon", "🛡️"); err != nil {
		t.Fatal(err)
	}
	if err := saveIrisThemeSetting(1, "chart", "2"); err != nil {
		t.Fatal(err)
	}
	if err := initIrisSchema(database); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadIrisTheme(database, 1)
	if err != nil || loaded.Icon != "🛡️" || loaded.Chart != 2 || loaded.Names["1"] != names["1"] {
		t.Fatalf("stored theme: %+v %v", loaded, err)
	}
	other, err := loadIrisTheme(database, 2)
	if err != nil || other.Icon != "⭐️" || other.Chart != 0 || other.Names["1"].I != "Конфигурация" {
		t.Fatalf("cross-chat leak: %+v %v", other, err)
	}
	// A failed batch must roll back both the reset and every already written row.
	if _, err := database.Exec(`CREATE TRIGGER reject_theme BEFORE INSERT ON iris_defaults WHEN NEW.setting='theme.rank.5' BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := saveIrisRankNames(database, 1, map[string]irisRankForms{"0": {I: "не сохранять"}, "5": {I: "ошибка"}}, true); err == nil {
		t.Fatal("expected batch failure")
	}
	after, err := loadIrisTheme(database, 1)
	if err != nil || !reflect.DeepEqual(after, loaded) {
		t.Fatalf("partially saved theme: %+v %v", after, err)
	}
	if err := saveIrisRankNames(database, 1, nil, true); err != nil {
		t.Fatal(err)
	}
	after, err = loadIrisTheme(database, 1)
	if err != nil || after.Names["1"].I != "Конфигурация" || after.Icon != loaded.Icon || after.Chart != loaded.Chart {
		t.Fatalf("reset destroyed unrelated settings: %+v %v", after, err)
	}
}

func TestIrisThemesConcurrentEdits(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	var wg sync.WaitGroup
	for rank := 0; rank <= 5; rank++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("rank-%d", rank)
			if err := saveIrisRankNames(database, 1, map[string]irisRankForms{fmt.Sprint(rank): {name, name, name, name, name}}, false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	theme, err := loadIrisTheme(database, 1)
	if err != nil {
		t.Fatal(err)
	}
	for rank := 0; rank <= 5; rank++ {
		if theme.Names[fmt.Sprint(rank)].I != fmt.Sprintf("rank-%d", rank) {
			t.Fatal("concurrent edits overwrote another rank")
		}
	}
}

func TestIrisThemeCommandsAuthorizationAndRendering(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,first_name,rank) VALUES(10,-100123,'Admin',5),(20,-100123,'User',1)`); err != nil {
		t.Fatal(err)
	}
	var output []string
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch filepath.Base(r.URL.Path) {
		case "sendMessage":
			var params struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
				t.Error(err)
			}
			output = append(output, params.Text)
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":101,"chat":{"id":-100123,"type":"supergroup"}}}`)
		case "getChatMember":
			fmt.Fprint(w, `{"ok":true,"result":{"status":"member","user":{"id":20,"first_name":"User"}}}`)
		default:
			t.Errorf("unexpected API call: %s", r.URL.Path)
		}
	})
	msg := &telego.Message{Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, From: &telego.User{ID: 20}}
	send := func(text string) {
		t.Helper()
		msg.Text = text
		if !dispatchIrisText(bot, msg, text) {
			t.Fatalf("unhandled: %s", text)
		}
	}
	for _, text := range []string{"!темы", "модераторы названия", "!темы графиков"} {
		send(text)
	}
	send("!темы 1")
	if irisRankTitle(msg.Chat.ID, 1) == "кадет" {
		t.Fatal("unprivileged theme update")
	}
	send("модераторы названия\n" + irisTestRankNames)
	if irisRankTitle(msg.Chat.ID, 1) == "<страж>" {
		t.Fatal("multiline update bypassed permissions")
	}
	msg.From.ID = 10
	send("!темы космос")
	if got := irisRankTitle(msg.Chat.ID, 1); got != "кадет" {
		t.Fatal(got)
	}
	send("модераторы названия\n" + irisTestRankNames)
	send("+админ иконка 🛡️")
	send("+тема графиков 1")
	before, err := loadIrisTheme(database, msg.Chat.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"!темы 99", "+тема графиков -1", "+админ иконка <b>⚠</b>", "-админ иконка trailing", "!темы 1\nignored", "модераторы названия\n1 и=изменение;р=изменения;д=изменению;т=изменением;мн=изменения\n5 плохая строка"} {
		send(bad)
		after, err := loadIrisTheme(database, msg.Chat.ID)
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("invalid input changed theme: %q %v", bad, err)
		}
	}
	profile := renderProfileText(msg.Chat.ID, profileTarget{id: 20, name: "User"}, profileData{rank: 1})
	if !strings.Contains(profile, "&lt;страж&gt;") || !strings.Contains(profile, "<b>звание:</b>") || strings.Contains(profile, "<страж>") {
		t.Fatal("custom profile rank not safely rendered: " + profile)
	}
	handleAdminList(bot, msg)
	adminList := output[len(output)-1]
	if !strings.Contains(adminList, "🛡️ <b>хранители:") || !strings.Contains(adminList, "&lt;стражи&gt;") {
		t.Fatal("admin list ignored custom theme: " + adminList)
	}
	if detail := renderCommandDetailText(msg.Chat.ID, "demote_me"); !strings.Contains(detail, "&lt;страж&gt;") {
		t.Fatal("DK detail ignored theme: " + detail)
	}
	msg.From.ID = 20
	if canUseCommand(bot, msg, "roles_manage") {
		t.Fatal("renaming a rank changed its authority")
	}
	var rank int
	if err := database.QueryRow(`SELECT rank FROM users WHERE user_id=20 AND chat_id=?`, msg.Chat.ID).Scan(&rank); err != nil || rank != 1 {
		t.Fatalf("theme changed stored rank: %d %v", rank, err)
	}
	msg.From.ID = 10
	// Disabling theme writes does not disable harmless read-only commands.
	appCfgMu.Lock()
	appCfg.CommandSettings["themes"] = commandSettingConfig{Enabled: false, MinRank: 5}
	appCfgMu.Unlock()
	send("!темы 0")
	if got := irisRankTitle(msg.Chat.ID, 1); got != "<страж>" {
		t.Fatal("disabled theme command executed: " + got)
	}
	send("!темы графиков")
	if !strings.Contains(output[len(output)-1], "текущая: 1") {
		t.Fatal("read-only themes command disabled with writes")
	}
}

func TestIrisChartThemesAffectOutput(t *testing.T) {
	for n, palette := range irisChartThemes {
		t.Run(palette.Name, func(t *testing.T) {
			irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			if err := saveIrisThemeSetting(1, "chart", fmt.Sprint(n)); err != nil {
				t.Fatal(err)
			}
			data, err := generateActivityChart(20, 1)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			var r, g, b uint8
			if _, err := fmt.Sscanf(palette.Background, "#%02x%02x%02x", &r, &g, &b); err != nil {
				t.Fatal(err)
			}
			if c := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); c != (color.NRGBA{r, g, b, 255}) {
				t.Fatalf("wrong chart background: %+v want=%s", c, palette.Background)
			}
			// The embedded Cyrillic font must leave ink in the title area.
			ink := 0
			bg := img.At(0, 0)
			for y := 18; y < 38; y++ {
				for x := 100; x < 660; x++ {
					if img.At(x, y) != bg {
						ink++
					}
				}
			}
			if ink < 100 {
				t.Fatal("missing Cyrillic chart title")
			}
			if dir := os.Getenv("OPENIRIS_QUOTE_PREVIEW_DIR"); dir != "" {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("activity-theme-%d.png", n)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestIrisMarketChartThemeInPrivateChat(t *testing.T) {
	database := irisUseTestDB(t)
	irisUseTestConfig(t, nil)
	old := allowedChatID
	allowedChatID = -100123
	t.Cleanup(func() { allowedChatID = old })
	if err := saveIrisThemeSetting(allowedChatID, "chart", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO iris_trades(chat_id,buyer_id,seller_id,buy_order_id,sell_order_id,quantity,price,created_at) VALUES(?,10,20,1,2,1,10,?)`, allowedChatID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	photos := 0
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) != "sendPhoto" {
			t.Errorf("unexpected request: %s", r.URL.Path)
			return
		}
		photos++
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		f, _, err := r.FormFile("photo")
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		img, err := png.Decode(f)
		if err != nil {
			t.Error(err)
			return
		}
		if c := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA); c != (color.NRGBA{0x17, 0x21, 0x2b, 255}) {
			t.Errorf("private market chart ignored group theme: %+v", c)
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":101,"chat":{"id":10,"type":"private"}}}`)
	})
	msg := &telego.Message{Chat: telego.Chat{ID: 10, Type: telego.ChatTypePrivate}, From: &telego.User{ID: 10}}
	if err := sendIrisMarketChart(bot, msg, 7); err != nil {
		t.Fatal(err)
	}
	if photos != 1 {
		t.Fatal("market chart not delivered")
	}
}

func TestIrisBatchDisplayNamesWithVIP(t *testing.T) {
	database := irisUseTestDB(t) // One connection: nested SELECTs would deadlock.
	if _, err := database.Exec(`INSERT INTO users(user_id,chat_id,nickname,first_name,username,is_vip,vip_emoji) VALUES(10,1,'Ник','Имя','name',1,'💎'),(20,1,'','Имя','name',0,'⭐'),(30,1,'','','username',1,'👑')`); err != nil {
		t.Fatal(err)
	}
	names := getDisplayNames(1, map[int64]string{10: "fallback", 20: "fallback", 30: "fallback", 40: "Неизвестный"})
	want := map[int64]string{10: "💎 Ник", 20: "Имя", 30: "👑 username", 40: "Неизвестный"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("batch names: %+v want=%+v", names, want)
	}
}
