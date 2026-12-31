package openiris

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	resize "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func TestMentionChatRetorts(t *testing.T) {
	irisUseTestDB(t)
	useChatGroup(t)
	irisUseTestConfig(t, nil)
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	old, me := localChat, meUser
	defer func() { localChat, meUser = old, me }()
	localChat = newMentionChat("invalid")
	meUser = &telego.User{ID: 99, Username: "test_bot", IsBot: true}
	msg := &telego.Message{From: &telego.User{ID: 2}, Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}}
	for i, text := range []string{"Ирис, ты ДУРА!", "@test_bot ты тупая", "Иди на хуй!", "ты долбоёб", "идиотка", "bitch", "клоунада", "бля как красиво", "Привет!", "неплохо", "весёлый человек"} {
		msg.MessageID = i + 1
		msg.Text = text
		handleMessage(bot, telego.Update{Message: msg})
	}
	msg.Text = "идиот"
	msg.From.IsBot = true
	handleMessage(bot, telego.Update{Message: msg})
	msg.From.IsBot = false
	msg.ForwardOrigin = &telego.MessageOriginUser{}
	handleMessage(bot, telego.Update{Message: msg})
	msg.ForwardOrigin = nil
	appCfgMu.Lock()
	appCfg.CommandSettings["ai_chat"] = commandSettingConfig{Enabled: false}
	appCfgMu.Unlock()
	handleMessage(bot, telego.Update{Message: msg})
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.Texts) != 1 {
		t.Fatalf("unexpected replies: %v", api.Texts)
	}
	for _, reply := range api.Texts {
		if !slices.Contains(chatRetorts, reply) {
			t.Errorf("not a retort: %s", reply)
		}
	}
}

func TestMentionJobSelection(t *testing.T) {
	photo := telego.Message{Photo: []telego.PhotoSize{{FileID: "small"}, {FileID: "large"}}}
	file := telego.Message{Document: &telego.Document{FileName: "code.py", FileID: "script"}}
	for _, tc := range []struct {
		msg               telego.Message
		prompt, kind, arg string
	}{
		{telego.Message{}, "py print(42)", "python", "print(42)"},
		{telego.Message{}, "запусти Python:\n```python\nprint(1)\n```", "python", "print(1)"},
		{telego.Message{}, "объясни python print(42)", "chat", "объясни python print(42)"},
		{telego.Message{}, "Найди в интернете: Go 1.26", "search", "Go 1.26"},
		{photo, "прочитай текст", "ocr", "прочитай текст"},
		{photo, "найди в интернете кота", "vision", "найди в интернете кота"},
		{file, "", "python-help", ""}, {file, "запусти", "python", "запусти"},
		{file, "python без запуска", "plain", "python без запуска"},
		{telego.Message{CaptionEntities: []telego.MessageEntity{{Type: telego.EntityTypeBlockquote, Length: 7}}, Document: file.Document}, "запусти", "plain", "запусти"},
	} {
		got := parseChatJob(&tc.msg, tc.prompt)
		if got.kind != tc.kind || got.text != tc.arg {
			t.Errorf("%s: %+v", tc.prompt, got)
		}
	}
}

func chatTestImage(t *testing.T) []byte {
	t.Helper()
	small := image.NewRGBA(image.Rect(0, 0, 120, 32))
	draw.Draw(small, small.Bounds(), image.White, image.Point{}, draw.Src)
	d := font.Drawer{Dst: small, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(10, 20)}
	d.DrawString("HELLO 12345")
	img := image.NewRGBA(image.Rect(0, 0, 720, 192))
	resize.NearestNeighbor.Scale(img, img.Bounds(), small, small.Bounds(), draw.Src, nil)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestMentionPhotoTelegram(t *testing.T) {
	irisUseTestDB(t)
	useChatGroup(t)
	irisUseTestConfig(t, nil)
	old, me := localChat, meUser
	defer func() { localChat, meUser = old, me }()
	meUser = &telego.User{ID: 99, Username: "test_bot", IsBot: true}
	path := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(path, chatTestImage(t), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string
			Messages []struct {
				Content string
				Images  [][]byte
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "qwen3-vl:2b" || len(body.Messages) != 1 || len(body.Messages[0].Images) != 1 || strings.Contains(body.Messages[0].Content, "SECRET") {
			t.Errorf("wrong image request: %v", err)
			return
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(body.Messages[0].Images[0]))
		if err != nil || cfg.Width != 384 || cfg.Height != 102 {
			t.Errorf("invalid dimensions: %v, %v", cfg, err)
		}
		fmt.Fprint(w, `{"message":{"content":"Это фото."}}`)
	}))
	defer server.Close()
	localChat = newMentionChat("invalid")
	localChat.visionEndpoint = server.URL
	var calls, replies int
	bot := irisTestBot(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getFile") {
			calls++
			fmt.Fprintf(w, `{"ok":true,"result":{"file_path":%q}}`, path)
			return
		}
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "Это фото.") {
			t.Errorf("reply: %s", data)
		}
		replies++
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":123}}`)
	})
	msg := &telego.Message{MessageID: 10, From: &telego.User{ID: 2}, Chat: telego.Chat{ID: -100123, Type: telego.ChatTypeSupergroup}, Photo: []telego.PhotoSize{{FileID: "photo"}}}
	handleMessage(bot, telego.Update{Message: msg})
	msg.Caption = "@test_bot что это?"
	msg.CaptionEntities = []telego.MessageEntity{{Type: telego.EntityTypeMention, Length: 9}}
	handleMessage(bot, telego.Update{Message: msg})
	msg.Caption = ""
	msg.CaptionEntities = nil
	msg.ReplyToMessage = &telego.Message{From: meUser, Text: "SECRET", MessageID: 122}
	handleMessage(bot, telego.Update{Message: msg})
	msg.ReplyToMessage.MessageID = 123
	handleMessage(bot, telego.Update{Message: msg})
	server.Close()
	if calls != 2 || replies != 2 {
		t.Fatalf("downloads=%d replies=%d", calls, replies)
	}
	if _, err := prepareChatPhoto([]byte("invalid"), 384); err == nil {
		t.Fatal("accepted invalid image")
	}
}

type chatSearchTransport func(*http.Request) (*http.Response, error)

func (f chatSearchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMentionSearch(t *testing.T) {
	c := newMentionChat("invalid")
	c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Host {
		case "api.mwmbl.org":
			if r.URL.Query().Get("s") != "C++ & Go" {
				t.Error("wrong query")
			}
			body = `[{"url":"javascript:bad","title":[{"value":"BAD"}]},{"url":"https://go.dev/","title":[{"value":"Go"},{"value":" source"}],"extract":[{"value":"Example"}]}]`
		case "ru.wikipedia.org":
			body = `{"query":{"pages":[{"pageid":10,"title":"Го","extract":"Язык"}]}}`
		default:
			t.Error("unexpected network access")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	out, _ := c.runJob(t.Context(), nil, chatJob{kind: "search", text: "C++ & Go"})
	if !strings.Contains(out.text, "Го\nЯзык") || !strings.Contains(out.text, "Go source\nExample") || strings.Contains(out.quote, "BAD") {
		t.Fatal(out)
	}
	checkChatDelivery(t, out, "Источники:\n1. Го\nhttps://ru.wikipedia.org/?curid=10\n2. Go source\nhttps://go.dev/")
}

func TestMentionQueueCancellation(t *testing.T) {
	irisUseTestConfig(t, nil)
	c := newMentionChat("invalid")
	c.slots <- struct{}{}
	c.slots <- struct{}{}
	bot := irisAutomationBot(t, &irisAutomationAPI{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := &telego.Message{From: &telego.User{ID: 123}, Chat: telego.Chat{ID: -10}}
	c.answer(ctx, bot, m, "вопрос")
	if _, busy := c.active.Load(m.From.ID); busy || len(c.slots) != 2 {
		t.Fatal("leaked request after cancellation")
	}
}

func TestMentionSearchPrivacy(t *testing.T) {
	const marker = "fixture-needle"
	irisUseTestConfig(t, func(cfg *appConfig) { cfg.XMPP.Password = marker })
	c := newMentionChat("http://model.invalid")
	c.client.Transport = chatSearchTransport(func(*http.Request) (*http.Response, error) { t.Error("sensitive lookup"); return nil, io.EOF })
	if hits, problem := c.lookup(t.Context(), marker); len(hits) != 0 || problem == "" {
		t.Fatal("expected refusal")
	}
	c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Host {
		case "model.invalid":
			data, _ := io.ReadAll(r.Body)
			if bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte("BAD")) {
				t.Error("unfiltered prompt")
			}
			mockCompletion(w, "Компилятор.", "stop")
		case "ru.wikipedia.org":
			fmt.Fprint(w, `{"query":{"pages":[{"pageid":1,"title":"LLVM","extract":"fixture-needle"}]}}`)
		case "api.mwmbl.org":
			fmt.Fprint(w, `[{"url":"https://test.invalid/fixture-needle","title":[{"value":"LLVM BAD"}]},{"url":"https://test.invalid/","title":[{"value":"LLVM fixture-needle"}]},{"url":"https://llvm.org/","title":[{"value":"LLVM"}],"extract":[{"value":"Компилятор"}]}]`)
		default:
			t.Error("unexpected network call")
		}
		return w.Result(), nil
	})
	hits, problem := c.lookup(t.Context(), "LLVM")
	out := c.searchResult(t.Context(), "Что такое LLVM?", hits, problem)
	if len(hits) != 1 || out.text != "Компилятор." || out.quote != "Источники:\n1. LLVM\nhttps://llvm.org/" {
		t.Fatal("incorrect source filtering")
	}
}

func TestMentionLookupFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{{503, "недоступен"}, {200, "Ничего"}} {
		c := newMentionChat("invalid")
		c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
			body := "{}"
			if r.URL.Host == "api.mwmbl.org" {
				body = `[{"url":"http://name:pass@example.org/","title":[{"value":"Private"}]},{"url":"file:///etc/hosts"}]`
			}
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		out, err := c.runJob(t.Context(), nil, chatJob{kind: "search", text: "Go"})
		if err != nil || !strings.Contains(out.text, tc.want) || out.quote != "" {
			t.Fatal(out, err)
		}
	}
}

func TestMentionInstalledTools(t *testing.T) {
	if os.Getenv("OPENIRIS_TEST_TOOLS") != "1" {
		t.Skip("opt in to installed local tools and live web search")
	}
	for _, tc := range []struct{ script, want string }{
		{"import math;print(math.factorial(6))", "720"}, {"print(1/0)", "ZeroDivisionError"}, {"print('x'*20000)", "сокращён"}, {"while True: pass", "остановлено"},
	} {
		start := time.Now()
		out := runChatPython(t.Context(), tc.script)
		if !strings.Contains(out, tc.want) {
			t.Errorf("Python: %s", searchLine(out, 250))
		}
		t.Logf("Python %s: %s", tc.want, time.Since(start))
	}
	photo, err := prepareChatPhoto(chatTestImage(t), 1800)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out := readChatText(t.Context(), photo)
	t.Log("OCR:", out, time.Since(start))
	if !strings.Contains(out, "12345") {
		t.Error("missing OCR digits")
	}
	start = time.Now()
	result, _ := localChat.runJob(t.Context(), nil, chatJob{kind: "search", text: "Linux"})
	out = result.quote
	t.Log("search:", searchLine(out, 130), time.Since(start))
	if !strings.Contains(out, "https://") {
		t.Error("missing search result")
	}
}

func TestMentionLocalVision(t *testing.T) {
	if os.Getenv("OPENIRIS_TEST_TOOLS") != "1" {
		t.Skip("opt in to local image model")
	}
	img := image.NewRGBA(image.Rect(0, 0, 224, 224))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(30, 30, 194, 194), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	answer, err := localChat.vision(t.Context(), "Какого цвета квадрат?", b.Bytes())
	t.Log(answer)
	if err != nil || !strings.Contains(strings.ToLower(answer), "красн") {
		t.Fatalf("vision: %v", err)
	}
}
