package openiris

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	"golang.org/x/image/webp"
)

func quoteTestAvatarPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 300, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 300; x++ {
			c := color.NRGBA{R: 240, A: 255}
			if x >= 100 && x < 200 {
				c = color.NRGBA{G: 200, A: 255}
			}
			if x >= 200 {
				c = color.NRGBA{B: 240, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestQuoteAvatarCropAndRender(t *testing.T) {
	photo, err := decodeQuoteAvatar(quoteTestAvatarPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	if photo.Bounds() != image.Rect(0, 0, 150, 150) {
		t.Fatal(photo.Bounds())
	}
	for _, x := range []int{1, 75, 148} {
		c := color.NRGBAModel.Convert(photo.At(x, 75)).(color.NRGBA)
		if c.G < 190 || c.R > 10 || c.B > 10 {
			t.Fatalf("profile photo was stretched instead of center-cropped: %v", c)
		}
	}
	author := quoteAuthor{UserID: 20, Name: "Алиса"}
	sources := []quoteSource{{Author: author, Text: "Привет!"}}
	data, err := renderQuoteWithAvatars(sources, quoteOptions{Format: "p"}, map[quoteAuthor]image.Image{author: photo})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	// PNG uses a 1.5x logical scale; its first 50px column is the circular avatar.
	if img.Bounds().Dx() >= 500 {
		t.Fatalf("short quote still has a fixed-width canvas: %v", img.Bounds())
	}
	greenPixels, textPixels := 0, 0
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 0; x < 75; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.G > 190 && c.R < 10 && c.B < 10 && c.A > 250 {
				greenPixels++
			}
		}
	}
	for y := 0; y < img.Bounds().Dy(); y++ {
		for x := 100; x < img.Bounds().Dx(); x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.R > 230 && c.G > 230 && c.B > 230 && c.A > 250 {
				textPixels++
			}
		}
	}
	if greenPixels < 3000 {
		t.Fatalf("actual avatar was not drawn: %d green pixels", greenPixels)
	}
	if textPixels < 200 {
		t.Fatalf("avatar clip obscured message text: %d white pixels", textPixels)
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatal("transparent corner lost")
	}
	if dir := os.Getenv("OPENIRIS_QUOTE_PREVIEW_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "quote-avatar.png"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuoteContentSizedLayoutAndOutput(t *testing.T) {
	regular, bold, err := quoteFontFaces(24)
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	defer bold.Close()
	nameRegular, name, err := quoteFontFaces(20)
	if err != nil {
		t.Fatal(err)
	}
	defer nameRegular.Close()
	defer name.Close()
	small, smallBold, err := quoteFontFaces(19)
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	defer smallBold.Close()
	short := []quoteSource{{Author: quoteAuthor{UserID: 20, Name: "Алиса"}, Text: "Да"}}
	long := []quoteSource{{Author: short[0].Author, Text: strings.Repeat("Длинное сообщение ", 15)}}
	blocks, width, _ := quoteLayout(short, quoteOptions{}, regular, name, small, smallBold, 24)
	_, longWidth, _ := quoteLayout(long, quoteOptions{}, regular, name, small, smallBold, 24)
	if width >= 250 || longWidth <= width+150 || blocks[0].Width != 100 {
		t.Fatalf("content sizing failed: short=%v long=%v block=%+v", width, longWidth, blocks[0])
	}
	if blocks[0].NameY != quoteInset+quoteCap(name) {
		t.Fatal("incorrect name inset")
	}
	for _, tc := range []struct {
		name    string
		sources []quoteSource
	}{{"short", short}, {"paragraph", long}, {"tall", []quoteSource{{Author: short[0].Author, Text: strings.Repeat("строка\n", 12)}}}} {
		data, err := renderQuote(tc.sources, quoteOptions{Format: "webp"})
		if err != nil {
			t.Fatal(err)
		}
		img, err := webp.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		b := img.Bounds()
		if max(b.Dx(), b.Dy()) != 512 || b.Dx() < 1 || b.Dy() < 1 {
			t.Fatalf("%s: %v", tc.name, b)
		}
		if tc.name == "short" && b.Dy() > 300 {
			t.Fatalf("short quote has excessive vertical padding: %v", b)
		}
		if tc.name == "tall" && b.Dx() >= 512 {
			t.Fatal("tall quote was padded to a square")
		}
		if dir := os.Getenv("OPENIRIS_QUOTE_PREVIEW_DIR"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "quote-"+tc.name+".webp"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, want := range map[string]string{"Алиса": "А", "Иван Петров": "ИП", "«Анна» Сергеевна Сидорова": "АС", "!!!": "?"} {
		if got := quoteInitials(name); got != want {
			t.Errorf("initials %s: %s want %s", name, got, want)
		}
	}
	if quotePeerIndex(quoteAuthor{ChatID: -1001234567890}) != int(int64(1234567890)%7) {
		t.Fatal("channel palette uses -100 prefix")
	}
}

func TestQuoteAvatarsTelegramSourcesAndPrivacy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		origin   telego.MessageOrigin
		chat     bool
		hidden   bool
		wantUser int64
		wantChat int64
		noPhoto  bool
	}{
		{name: "user", wantUser: 20},
		{name: "forwarded-user", origin: &telego.MessageOriginUser{SenderUser: telego.User{ID: 30, FirstName: "Боб"}}, wantUser: 30},
		{name: "channel", origin: &telego.MessageOriginChannel{Chat: telego.Chat{ID: -100456, Title: "Канал"}}, wantChat: -100456},
		{name: "sender-chat", chat: true, wantChat: -100789},
		{name: "hidden-forward", origin: &telego.MessageOriginHiddenUser{SenderUserName: "Секрет"}},
		{name: "anonymous", hidden: true},
		{name: "no-public-photo", wantUser: 20, noPhoto: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			irisUseTestDB(t)
			avatarPNG := quoteTestAvatarPNG(t)
			calls := make(map[string]int)
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				method := path.Base(r.URL.Path)
				calls[method]++
				w.Header().Set("Content-Type", "application/json")
				switch method {
				case "getUserProfilePhotos":
					var params struct {
						UserID int64 `json:"user_id"`
						Limit  int   `json:"limit"`
					}
					if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
						t.Error(err)
					}
					if params.UserID != tc.wantUser || params.Limit != 1 {
						t.Errorf("wrong profile request: %+v", params)
					}
					if tc.noPhoto {
						fmt.Fprint(w, `{"ok":true,"result":{"total_count":0,"photos":[]}}`)
						return
					}
					fmt.Fprint(w, `{"ok":true,"result":{"total_count":1,"photos":[[{"file_id":"avatar-id","width":160,"height":160}]]}}`)
				case "getChat":
					var params struct {
						ChatID int64 `json:"chat_id"`
					}
					if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
						t.Error(err)
					}
					wantID := tc.wantChat
					if tc.noPhoto {
						wantID = tc.wantUser
					}
					if params.ChatID != wantID {
						t.Errorf("wrong chat avatar: %+v", params)
					}
					if tc.noPhoto {
						fmt.Fprintf(w, `{"ok":true,"result":{"id":%d,"type":"private"}}`, wantID)
						return
					}
					fmt.Fprintf(w, `{"ok":true,"result":{"id":%d,"type":"channel","title":"Канал","photo":{"small_file_id":"avatar-id"}}}`, tc.wantChat)
				case "getFile":
					fmt.Fprint(w, `{"ok":true,"result":{"file_id":"avatar-id","file_path":"photos/avatar.png"}}`)
				case "avatar.png":
					if !strings.Contains(r.URL.Path, "/file/bot") {
						t.Error("download ignored bot API root")
					}
					w.Header().Set("Content-Type", "image/png")
					w.Write(avatarPNG)
				default:
					t.Errorf("unexpected request %s", method)
				}
			})
			now := time.Now()
			msg := quoteTestMessage(90, 42, "Привет", now)
			msg.ForwardOrigin = tc.origin
			if tc.chat {
				msg.SenderChat = &telego.Chat{ID: tc.wantChat, Title: "Чат"}
			}
			if tc.hidden {
				if _, err := db.Exec(`INSERT INTO quote_preferences(chat_id,user_id,hidden) VALUES(?,?,1)`, msg.Chat.ID, msg.From.ID); err != nil {
					t.Fatal(err)
				}
			}
			sources, err := anonymizeQuoteSources(db, msg.Chat.ID, []quoteSource{quoteSourceOf(msg, now), quoteSourceOf(msg, now)})
			if err != nil {
				t.Fatal(err)
			}
			avatars := loadQuoteAvatars(bot, sources)
			if tc.wantUser == 0 && tc.wantChat == 0 {
				if len(calls) != 0 || len(avatars) != 0 {
					t.Fatalf("anonymous identity looked up: %v", calls)
				}
				return
			}
			method := "getUserProfilePhotos"
			if tc.wantChat != 0 {
				method = "getChat"
			}
			if calls[method] != 1 {
				t.Fatalf("duplicate or missing avatar lookup: %v", calls)
			}
			if tc.noPhoto {
				if calls["getFile"] != 0 || avatars[sources[0].Author] != nil {
					t.Fatal("no-photo fallback failed")
				}
				return
			}
			if calls["getFile"] != 1 || calls["avatar.png"] != 1 || avatars[sources[0].Author] == nil {
				t.Fatalf("photo not loaded: %v", calls)
			}
		})
	}
}

func TestQuoteAvatarInvalidImages(t *testing.T) {
	if _, err := decodeQuoteAvatar([]byte("not an image")); err == nil {
		t.Fatal("invalid image accepted")
	}
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 5000, 1))); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeQuoteAvatar(data.Bytes()); err == nil {
		t.Fatal("excessive image dimension accepted")
	}
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if path.Base(r.URL.Path) == "getUserProfilePhotos" {
			fmt.Fprint(w, `{"ok":false,"error_code":403,"description":"Forbidden"}`)
			return
		}
		if path.Base(r.URL.Path) == "getChat" {
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Chat not found"}`)
			return
		}
		t.Errorf("unexpected avatar request %s", r.URL.Path)
	})
	sources := []quoteSource{{Author: quoteAuthor{UserID: 20, Name: "Алиса"}}}
	if img := loadQuoteAvatars(bot, sources)[sources[0].Author]; img != nil {
		t.Fatal("failed lookup did not fall back")
	}
}

func TestQuoteAvatarDownloadFailuresAndLocalServer(t *testing.T) {
	for _, tc := range []string{"get-file-error", "oversized", "http-error", "redirect", "bad-image", "local-file"} {
		t.Run(tc, func(t *testing.T) {
			avatarPNG := quoteTestAvatarPNG(t)
			localPath := filepath.Join(t.TempDir(), "avatar.png")
			if err := os.WriteFile(localPath, avatarPNG, 0600); err != nil {
				t.Fatal(err)
			}
			downloads := 0
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				if path.Base(r.URL.Path) == "getFile" {
					w.Header().Set("Content-Type", "application/json")
					if tc == "get-file-error" {
						fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Invalid file"}`)
						return
					}
					filePath := "photos/avatar.png"
					if tc == "local-file" {
						filePath = localPath
					}
					size := 0
					if tc == "oversized" {
						size = 4<<20 + 1
					}
					result := map[string]any{"ok": true, "result": map[string]any{"file_path": filePath, "file_size": size}}
					json.NewEncoder(w).Encode(result)
					return
				}
				downloads++
				switch tc {
				case "http-error":
					http.Error(w, "not found", 404)
				case "redirect":
					if path.Base(r.URL.Path) == "elsewhere" {
						t.Error("followed avatar redirect")
					}
					http.Redirect(w, r, "/elsewhere", 302)
				case "bad-image":
					fmt.Fprint(w, "not an image")
				default:
					t.Errorf("unexpected download for %s", tc)
				}
			})
			photo, err := downloadQuoteAvatar(bot, "avatar")
			if tc == "local-file" {
				if err != nil || photo == nil {
					t.Fatalf("local Bot API file failed: %v", err)
				}
			} else if err == nil || photo != nil {
				t.Fatal("invalid download accepted")
			}
			wantDownloads := 1
			if tc == "get-file-error" || tc == "oversized" || tc == "local-file" {
				wantDownloads = 0
			}
			if downloads != wantDownloads {
				t.Fatalf("downloads=%d want=%d", downloads, wantDownloads)
			}
		})
	}
}

func TestQuoteAuthorLabelNeverDisappears(t *testing.T) {
	regular, bold, err := quoteFontFaces(20)
	if err != nil {
		t.Fatal(err)
	}
	defer regular.Close()
	defer bold.Close()
	for _, tc := range []struct{ name, username, want string }{
		{"Алиса", "alice", "Алиса"},
		{"𝓐𝓵𝓲𝓬𝓮", "alice", "Alice"},
		{"🦦", "gvkap", "@gvkap"},
		{"\u200b\u2800\u3164\ufe0f", "gvkap", "@gvkap"},
		{" ", "gvkap", "@gvkap"},
		{"🦦", "", "Участник"},
		{"🦦 Алиса", "alice", "Алиса"},
		{"Скрытый автор", "", "Скрытый автор"},
		{"Аноним", "", "Аноним"},
	} {
		t.Run(tc.name+tc.username, func(t *testing.T) {
			author := quoteAuthor{UserID: 20, Name: tc.name, Username: tc.username}
			if got := quoteAuthorLabel(bold, author); got != tc.want {
				t.Fatalf("label=%q want=%q", got, tc.want)
			}
			data, err := renderQuote([]quoteSource{{Author: author, Text: "Крымский мостик"}}, quoteOptions{Format: "p"})
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			// Author id 20 has a pink accent. Count actual header pixels, not
			// the avatar or the white message text, to catch an empty header.
			pixels := 0
			for y := 15; y < 60 && y < img.Bounds().Dy(); y++ {
				for x := 114; x < img.Bounds().Dx()-15; x++ {
					c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
					if c.R > 170 && c.B > 120 && int(c.R)-int(c.G) > 35 && c.A > 240 {
						pixels++
					}
				}
			}
			if pixels < 20 {
				t.Fatalf("author header rendered blank: %d accent pixels", pixels)
			}
			if dir := os.Getenv("OPENIRIS_QUOTE_PREVIEW_DIR"); dir != "" && tc.name == "🦦" && tc.username == "gvkap" {
				if err := os.WriteFile(filepath.Join(dir, "quote-username-fallback.png"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestQuotePublicAvatarFallbackAndPrivacy(t *testing.T) {
	for _, tc := range []string{"empty-profile", "profile-error", "profile-download-error", "small-public-file-error", "anonymous", "hidden-forward"} {
		t.Run(tc, func(t *testing.T) {
			irisUseTestDB(t)
			irisUseTestConfig(t, nil)
			resetQuoteHistory(t)
			avatarPNG := quoteTestAvatarPNG(t)
			calls := make(map[string]int)
			bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
				method := path.Base(r.URL.Path)
				calls[method]++
				w.Header().Set("Content-Type", "application/json")
				switch method {
				case "getUserProfilePhotos":
					if tc == "profile-error" {
						fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"profile unavailable"}`)
						return
					}
					if tc == "profile-download-error" {
						fmt.Fprint(w, `{"ok":true,"result":{"total_count":1,"photos":[[{"file_id":"bad-profile"}]]}}`)
						return
					}
					fmt.Fprint(w, `{"ok":true,"result":{"total_count":0,"photos":[]}}`)
				case "getChat":
					var params struct {
						ChatID int64 `json:"chat_id"`
					}
					if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
						t.Error(err)
					}
					if params.ChatID != 20 {
						t.Errorf("wrong photo identity: %d", params.ChatID)
					}
					fmt.Fprint(w, `{"ok":true,"result":{"id":20,"type":"private","photo":{"small_file_id":"public-small","big_file_id":"public-big"}}}`)
				case "getFile":
					var params struct {
						FileID string `json:"file_id"`
					}
					if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
						t.Error(err)
					}
					if params.FileID == "bad-profile" || (tc == "small-public-file-error" && params.FileID == "public-small") {
						fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"file unavailable"}`)
						return
					}
					fmt.Fprint(w, `{"ok":true,"result":{"file_path":"photos/avatar.png"}}`)
				case "avatar.png":
					w.Header().Set("Content-Type", "image/png")
					w.Write(avatarPNG)
				case "sendPhoto":
					if err := r.ParseMultipartForm(4 << 20); err != nil {
						t.Error(err)
						return
					}
					defer r.MultipartForm.RemoveAll()
					if len(r.MultipartForm.File["photo"]) != 1 {
						t.Error("quote missing")
						return
					}
					f, err := r.MultipartForm.File["photo"][0].Open()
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
					green := 0
					for y := 0; y < img.Bounds().Dy(); y++ {
						for x := 0; x < 75; x++ {
							c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
							if c.G > 190 && c.R < 10 && c.B < 10 && c.A > 250 {
								green++
							}
						}
					}
					if tc == "anonymous" || tc == "hidden-forward" {
						if green != 0 {
							t.Error("anonymous quote contains actual photo")
						}
					} else if green < 3000 {
						t.Errorf("public avatar missing: %d green pixels", green)
					}
					fmt.Fprint(w, `{"ok":true,"result":{"message_id":101,"chat":{"id":-100123,"type":"supergroup"}}}`)
				default:
					t.Errorf("unexpected request %s", method)
				}
			})
			now := time.Now()
			msg := quoteTestMessage(100, 42, "q p", now)
			msg.ReplyToMessage = quoteTestMessage(90, 42, "Крымский мостик", now)
			msg.ReplyToMessage.From.FirstName = "\u2800🦦"
			msg.ReplyToMessage.From.Username = "gvkap"
			if tc == "anonymous" {
				if _, err := db.Exec(`INSERT INTO quote_preferences(chat_id,user_id,hidden) VALUES(?,?,1)`, msg.Chat.ID, int64(20)); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "hidden-forward" {
				msg.ReplyToMessage.ForwardOrigin = &telego.MessageOriginHiddenUser{SenderUserName: "gvkap"}
			}
			if err := handleQuote(bot, msg, "q p", "quote"); err != nil {
				t.Fatal(err)
			}
			if calls["sendPhoto"] != 1 {
				t.Fatal("quote not sent")
			}
			if tc == "anonymous" || tc == "hidden-forward" {
				if len(calls) != 1 {
					t.Fatalf("anonymous author looked up: %v", calls)
				}
			} else if calls["getChat"] != 1 || calls["avatar.png"] != 1 {
				t.Fatalf("public photo fallback failed: %v", calls)
			}
		})
	}
}
