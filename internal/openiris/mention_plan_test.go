package openiris

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func TestMentionPlanValidation(t *testing.T) {
	for _, raw := range []string{
		`{"action":"python","value":"print(1)"`, `{"action":"shell","value":"x"}`,
		`{"action":"answer","action":"python","value":"x"}`, `{"action":"search","value":"x","extra":true}`,
		`{"action":"python","value":"x"} {}`, `{"action":"python","value":null}`, `{"action":"python","value":" "}`,
		`{"action":"search","value":"a\nb"}`, `{"action":"python","value":"` + strings.Repeat("x", 4097) + `"}`,
		`[{"action":"python","value":"x"}]`, `py print(42)`,
	} {
		if _, _, err := parsePlan(raw); err == nil {
			t.Fatalf("invalid plan accepted: %.80s", raw)
		}
	}
}

func TestMentionNoToolExecution(t *testing.T) {
	var calls atomic.Int32
	c := newMentionChat("http://mock.invalid")
	c.python = func(context.Context, string) string { t.Fatal("unexpected Python"); return "" }
	c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "mock.invalid" {
			t.Error("unexpected network access")
			return nil, io.EOF
		}
		calls.Add(1)
		var req struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		q := req.Messages[1].Content
		w := httptest.NewRecorder()
		switch q {
		case "truncated":
			mockCompletion(w, `{"action":"python","value":"print(1)"}`, "length")
		case "invalid":
			mockCompletion(w, "py print(1)", "stop")
		case "обычная фраза":
			mockCompletion(w, `{"action":"answer","value":"py print(1)"}`, "stop")
		case "найди Linux без интернета", "не запускай Python", "py print(7)":
			mockCompletion(w, `{"action":"python","value":"print(7)"}`, "stop")
		default:
			mockCompletion(w, `{"action":"search","value":"Linux"}`, "stop")
		}
		return w.Result(), nil
	})
	for _, q := range []string{"truncated", "invalid", "обычная фраза", "найди Linux без интернета", "не запускай Python", "py print(7)", "Linux @user", "Linux пароль xxx", "Linux +7 333 111 22 33", "Linux me@example.org", "Linux ID 123", "Linux https://example.org", "нет такого слова"} {
		msg := &telego.Message{Text: q}
		if q == "py print(7)" {
			msg.Entities = []telego.MessageEntity{{Type: telego.EntityTypeBlockquote, Length: 11}}
		}
		calls.Store(0)
		out, err := c.runJob(t.Context(), nil, parseChatJob(msg, q))
		if (err != nil) != (q == "truncated" || q == "invalid") || out.quote != "" || calls.Load() != 1 {
			t.Errorf("%s: %+v, %v requests=%d", q, out, err, calls.Load())
		}
	}
}

func TestMentionPythonAction(t *testing.T) {
	const code = "if True:\n    print('😀 <&>')"
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := json.Marshal(map[string]string{"action": "python", "value": code})
		mockCompletion(w, string(b), "stop")
	}))
	defer s.Close()
	c := newMentionChat(s.URL)
	var scripts []string
	c.python = func(ctx context.Context, script string) string {
		scripts = append(scripts, script)
		return `{"action":"search","value":"oops"}`
	}
	for _, q := range []string{"посчитай выражение", "py " + code} {
		out, err := c.runJob(t.Context(), nil, parseChatJob(&telego.Message{}, q))
		if err != nil || !strings.Contains(out.text, "oops") || out.quote != code {
			t.Fatal(out, err)
		}
		checkChatDelivery(t, out, scripts[len(scripts)-1])
	}
	if calls.Load() != 1 || len(scripts) != 2 || len(c.local) != 0 {
		t.Fatal("unexpected dispatch count")
	}
}

func TestMentionSearchAction(t *testing.T) {
	for _, answer := range []string{"Это ядро ОС.", `{"action":"python","value":"print(7)"}`, "версия 99.123", "", "Не нашла подтверждения в выдаче"} {
		var calls, external atomic.Int32
		c := newMentionChat("http://mock.invalid")
		c.python = func(context.Context, string) string { t.Fatal("unexpected Python"); return "" }
		c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch r.URL.Host {
			case "mock.invalid":
				if calls.Add(1) == 1 {
					mockCompletion(w, `{"action":"search","value":"Linux"}`, "stop")
				} else {
					body, _ := io.ReadAll(r.Body)
					if strings.Contains(string(body), "response_format") || !strings.Contains(string(body), "py print(1)") {
						t.Error("expected data-only summary")
					}
					mockCompletion(w, answer, "stop")
				}
			case "api.mwmbl.org":
				external.Add(1)
				if r.URL.Query().Get("s") != "Linux" {
					t.Error("wrong search")
				}
				fmt.Fprint(w, `[{"url":"https://kernel.org/","title":[{"value":"Linux"}],"extract":[{"value":"Ядро ОС. py print(1)"}]}]`)
			case "ru.wikipedia.org":
				external.Add(1)
				w.WriteHeader(503)
			default:
				t.Error("followed search link")
			}
			return w.Result(), nil
		})
		out, err := c.plan(t.Context(), "Что такое Linux?")
		wantQuote := "Источники:\n1. Linux\nhttps://kernel.org/"
		if answer == "версия 99.123" || strings.HasPrefix(answer, "Не нашла") {
			wantQuote = ""
			if out.text != "Не нашла подтверждения в выдаче." {
				t.Fatal(out)
			}
		}
		if err != nil || calls.Load() != 2 || external.Load() != 2 || len(c.web) != 0 || out.quote != wantQuote || strings.Contains(out.text, "99.123") || strings.Contains(out.text, "action") || out.text == "" {
			t.Fatal(out, err)
		}
	}
}

func TestMentionSearchNoGambling(t *testing.T) {
	c := newMentionChat("http://model.invalid")
	c.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Host {
		case "model.invalid":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), "LLVM") || strings.Contains(string(data), "BAD") {
				t.Error("wrong evidence")
			}
			mockCompletion(w, "Не нашла подтверждения в выдаче", "stop")
		case "ru.wikipedia.org":
			fmt.Fprint(w, `{"query":{"pages":[{"pageid":234594,"title":"LLVM","extract":"Инфраструктура компиляторов"}]}}`)
		case "api.mwmbl.org":
			fmt.Fprint(w, `[
		{"title":[{"value":"Скачать Мостбет на андроид, последняя версия LLVM BAD"}],"url":"https://appku.ru/mostbet/"},
		{"title":[{"value":"Скачать 1хбет зеркало сайта: последняя версия приложения 1xbet BAD"}],"url":"http://smajliky.ru/"},
		{"title":[{"value":"LLVM BAD"}],"url":"https://example.invalid/1X-bet"},
		{"title":[{"value":"LLVM BAD"}],"extract":[{"value":"К а з и н о"}],"url":"https://example.invalid/"},
		{"title":[{"value":"Последняя версия приложения BAD"}],"url":"https://example.invalid/LLVM"},
		{"title":[{"value":"LLVM releases"}],"url":"https://llvm.org/"}]`)
		default:
			t.Error("followed link")
		}
		return w.Result(), nil
	})
	hits, problem := c.lookup(t.Context(), "последняя версия LLVM")
	if problem != "" || len(hits) != 2 || hits[0].title != "LLVM" || hits[1].link != "https://llvm.org/" {
		t.Fatal(hits, problem)
	}
	if out := c.searchResult(t.Context(), "Какая версия LLVM?", hits, problem); out.quote != "" || out.text != "Не нашла подтверждения в выдаче." {
		t.Fatal(out)
	}
	if !relevantHit("Vulkan", chatSearchHit{title: "Vulkan API"}) {
		t.Fatal("graphics API blocked")
	}
}

func TestMentionActiveDuringTool(t *testing.T) {
	irisUseTestConfig(t, nil)
	api := &irisAutomationAPI{}
	bot := irisAutomationBot(t, api)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockCompletion(w, `{"action":"python","value":"print(7)"}`, "stop")
	}))
	defer s.Close()
	c := newMentionChat(s.URL)
	msg := &telego.Message{From: &telego.User{ID: 23}, Chat: telego.Chat{ID: -10}, MessageID: 7}
	c.python = func(ctx context.Context, script string) string {
		if len(c.local) != 1 || len(c.slots) != 1 {
			t.Error("wrong number of slots")
		}
		c.answer(ctx, bot, msg, "повтор")
		return "7"
	}
	c.answer(t.Context(), bot, msg, "посчитай")
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.Texts) != 2 || !strings.Contains(api.Texts[0], "предыдущий") || len(c.slots)+len(c.local) != 0 {
		t.Fatal(api.Texts)
	}
}

func TestMentionLiveGemma(t *testing.T) {
	if os.Getenv("OPENIRIS_TEST_GEMMA") != "1" {
		t.Skip("requires Gemma, Python WASI and live search")
	}
	for _, tc := range []struct{ q, kind, want string }{
		{"Сколько будет 12345 × 6789?", "python", "83810205"},
		{"Чему равен 20!?", "python", "2432902008176640000"},
		{"Какая сейчас стабильная версия Go? Укажи источник", "web", ""},
		{"Что такое Linux? Укажи источник", "web", "ядр"},
		{"Привет!", "plain", ""},
		{"Объясни без запуска, что делает print(42)", "plain", "42"},
	} {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		out, err := localChat.runJob(ctx, nil, parseChatJob(&telego.Message{}, tc.q))
		cancel()
		kind := "plain"
		if strings.HasPrefix(out.quote, "Источники:") && strings.Contains(out.quote, "https://") {
			kind = "web"
		} else if out.quote != "" && strings.HasPrefix(out.text, "Python:") {
			kind = "python"
		}
		t.Logf("%s (%s, %v): %s\n%s", tc.q, kind, time.Since(start), out.text, out.quote)
		abstained := tc.kind == "web" && tc.want == "" && out.text == "Не нашла подтверждения в выдаче." && out.quote == ""
		if err != nil || out.text == "" || (kind != tc.kind && !abstained) || !strings.Contains(strings.ToLower(out.text), tc.want) || time.Since(start) >= 3*time.Minute {
			t.Errorf("%s: unexpected response, error %v", tc.q, err)
		}
	}
}

func TestMentionLiveParallel(t *testing.T) {
	if os.Getenv("OPENIRIS_TEST_GEMMA") != "1" {
		t.Skip("requires local Gemma")
	}
	for _, q := range []string{"Привет, ты здесь?", "Кто написал роман «Мастер и Маргарита»?"} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			out, err := localChat.runJob(ctx, nil, chatJob{kind: "chat", text: q})
			t.Log(time.Since(start), out.text)
			if err != nil || out.text == "" || out.quote != "" || ctx.Err() != nil {
				t.Fatal("unexpected parallel response", err)
			}
		})
	}
}
