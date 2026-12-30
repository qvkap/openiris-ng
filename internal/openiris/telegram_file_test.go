package openiris

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func fileTestBot(t *testing.T, h http.HandlerFunc) *telego.Bot {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	bot, err := telego.NewBot("123456789:"+strings.Repeat("a", 35), telego.WithAPIServer(s.URL), telego.WithAPICaller(newTelegramCaller()), telego.WithDiscardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return bot
}

func TestTelegramFileDisconnect(t *testing.T) {
	var requests atomic.Int32
	bot := fileTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			if !r.Close {
				t.Error("expected a fresh connection")
			}
			if requests.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			fmt.Fprint(w, `{"ok":true,"result":{"file_path":"photos/test.jpg"}}`)
			return
		}
		fmt.Fprint(w, "picture")
	})
	got, err := localChat.download(t.Context(), bot, "photo", 32)
	if err != nil || string(got) != "picture" || requests.Load() != 2 {
		t.Fatalf("after disconnect: %q, %v, %d attempts", got, err, requests.Load())
	}
}

func TestTelegramImageFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.png")
	if err := os.WriteFile(path, chatTestImage(t), 0600); err != nil {
		t.Fatal(err)
	}
	var lookups atomic.Int32
	bot := fileTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		var req telego.GetFileParams
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		switch req.FileID {
		case "medium":
			fmt.Fprintf(w, `{"ok":true,"result":{"file_path":%q}}`, path)
		case "huge":
			fmt.Fprint(w, `{"ok":true,"result":{"file_path":"photos/test.jpg","file_size":5242881}}`)
		default:
			w.WriteHeader(400)
			fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"file unavailable"}`)
		}
	})
	ctx := withTelegramAttachment(t.Context(), bot, "medium")
	msg := &telego.Message{Photo: []telego.PhotoSize{{FileID: "medium", Width: 640, Height: 480}, {FileID: "large", Width: 1280, Height: 960}}}
	job := parseChatJob(msg, "прочитай текст")
	if job.fileID != "large" || job.fallbackID != "medium" {
		t.Fatalf("sizes: %+v", job)
	}
	job.kind = "vision"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"content":"Фото получено"}}`)
	}))
	defer server.Close()
	c := newMentionChat("invalid")
	c.visionEndpoint = server.URL
	got, err := c.runJob(ctx, bot, job)
	if err != nil || got.text != "Фото получено" || got.quote != "" {
		t.Fatalf("fallback: %q %v", got.text, err)
	}
	if _, err := downloadTGFileBytes(ctx, bot, "medium"); err != nil || lookups.Load() != 2 {
		t.Fatal("bridge did not share the lookup")
	}
	for _, id := range []string{"large", "huge"} {
		got, err = c.runJob(ctx, bot, chatJob{kind: "vision", fileID: id})
		if err != nil || strings.Contains(got.text, "5 МиБ") != (id == "huge") {
			t.Errorf("%s: %s, %v", id, got.text, err)
		}
	}
}

func TestTelegramTypingStops(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{}, 1)
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		var action struct {
			Action string
			Thread int `json:"message_thread_id"`
		}
		if !strings.HasSuffix(r.URL.Path, "/sendChatAction") || json.NewDecoder(r.Body).Decode(&action) != nil || action.Action != "typing" || action.Thread != 32 {
			t.Error("typing in wrong topic")
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
		done <- struct{}{}
	})
	stop := startChatTyping(ctx, bot, &telego.Message{Chat: telego.Chat{ID: -100}, IsTopicMessage: true, MessageThreadID: 32})
	defer stop()
	select {
	case <-done:
		stop()
	case <-time.After(4 * time.Second):
		t.Fatal("typing indicator not sent")
	}
}

// Opt in explicitly: fetch the configured group's public photo with the real
// Bot API, without sending messages, starting polling or logging identifiers.
func TestTelegramLivePhoto(t *testing.T) {
	config := os.Getenv("OPENIRIS_TEST_PHOTO_CONFIG")
	if config == "" {
		t.Skip("set OPENIRIS_TEST_PHOTO_CONFIG for live Telegram getFile")
	}
	cfg, err := parseConfigFile(config)
	if err != nil {
		t.Fatal("config unavailable")
	}
	bot, err := telego.NewBot(cfg.Bot.Token, telego.WithAPIServer(strings.TrimRight(cfg.Bot.APIBase, "/")), telego.WithAPICaller(newTelegramCaller()), telego.WithDiscardLogger())
	if err != nil {
		t.Fatal("bot configuration invalid")
	}
	chat, err := bot.GetChat(&telego.GetChatParams{ChatID: telego.ChatID{ID: cfg.Bot.AllowedChatID}})
	if err != nil || chat == nil || chat.Photo == nil {
		t.Fatal("group photo unavailable")
	}
	data, err := localChat.download(t.Context(), bot, chat.Photo.SmallFileID, 5<<20)
	if err != nil {
		t.Fatal("group photo download failed")
	}
	imageCfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal("image decoding failed")
	}
	if _, err := prepareChatPhoto(data, 384); err != nil {
		t.Fatal("image preprocessing failed")
	}
	t.Logf("Downloaded and decoded %dx%d photo (%d bytes)", imageCfg.Width, imageCfg.Height, len(data))
}
