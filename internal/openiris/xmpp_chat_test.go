package openiris

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mymmrac/telego"
)

func xmppTestSession(t *testing.T) (net.Conn, *xml.Decoder, *irisAutomationAPI) {
	t.Helper()
	bot, api, _ := routingFixture(t)
	oldX, oldTG := globalXMPPClient, globalTGBot
	c := &xmppClient{nick: "iris", room: "room.test", domain: "test", stopCh: make(chan struct{}), onMsg: handleXMPPMessage}
	globalXMPPClient, globalTGBot = c, bot
	appCfgMu.Lock()
	appCfg.Bridge = bridgeConfig{Enabled: true, AllowedThreads: "general,7"}
	appCfgMu.Unlock()
	server, peer := net.Pipe()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer server.Close(); _ = c.serve(server) }()
	t.Cleanup(func() {
		peer.Close()
		<-done
		waitXMPPJobs(t)
		globalXMPPClient, globalTGBot = oldX, oldTG
	})
	d := xml.NewDecoder(peer)
	for {
		tok, err := d.Token()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := tok.(xml.StartElement); ok {
			break
		}
	}
	if _, err := io.WriteString(peer, "<stream:stream xmlns:stream='http://etherx.jabber.org/streams'>"); err != nil {
		t.Fatal(err)
	}
	return peer, d, api
}

func waitXMPPJobs(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(localChat.xmppJobs) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("XMPP jobs leaked")
		}
		time.Sleep(time.Millisecond)
	}
}

func xmppWrite(t *testing.T, peer net.Conn, nick, body string) {
	t.Helper()
	if _, err := fmt.Fprintf(peer, "<message from='room.test/%s' type='groupchat'><body>%s</body></message>", xmlEsc(nick), xmlEsc(body)); err != nil {
		t.Fatal(err)
	}
}

func xmppRead(t *testing.T, d *xml.Decoder) string {
	t.Helper()
	var stanza struct {
		To   string `xml:"to,attr"`
		Body string `xml:"body"`
	}
	if err := d.Decode(&stanza); err != nil || stanza.To != "room.test" {
		t.Fatal("missing room reply", err)
	}
	return stanza.Body
}

func TestXMPPAddress(t *testing.T) {
	for _, text := range []string{"Ирис, вопрос", "IRIS: вопрос", "@iris вопрос"} {
		if p, ok := xmppAddress(text, "iris"); !ok || p != "вопрос" {
			t.Error(text)
		}
	}
	for _, text := range []string{"@iris2 вопрос", "Ириска, вопрос", "> Ирис, вопрос", "привет @iris вопрос"} {
		if _, ok := xmppAddress(text, "iris"); ok {
			t.Error(text)
		}
	}
}

func TestXMPPStream(t *testing.T) {
	peer, d, api := xmppTestSession(t)
	for _, s := range []string{
		`<message type='groupchat' from='other.test/x'><body>Ирис, zov</body></message>`,
		`<message type='groupchat' from='room.test/x'><body>Ирис, zov</body><delay xmlns='urn:xmpp:delay'/></message>`,
		`<message type='groupchat' from='room.test/x'><body>Ирис, zov</body><encrypted xmlns='urn:xmpp:omemo:2'/></message>`,
		`<message type='groupchat' from='room.test/iris'><body>Ирис, zov</body></message>`,
	} {
		if _, err := io.WriteString(peer, s); err != nil {
			t.Fatal(err)
		}
	}
	handleXMPPMessage(xmppIncoming{Room: "room.test", Nick: "x", Body: "Ирис, zov", Encrypted: true, Session: t.Context()})
	for _, body := range []string{"Ирис, бан 42", "@iris /q", "Ирис,", "бан это перебор", "обычное сообщение"} {
		xmppWrite(t, peer, "x", body)
	}
	xmppWrite(t, peer, "alice", "Ирис, zov")
	if got := xmppRead(t, d); got != "alice: ZOVZOVZOVOZOVOZOVOZV" {
		t.Fatal(got)
	}
	waitXMPPJobs(t)
	localChat.python = func(_ context.Context, s string) string { return "<ok>&" }
	code := "if 2 < 3:\n    print('<ok>&')"
	xmppWrite(t, peer, "alice", "iris: py "+code)
	if got := xmppRead(t, d); got != "alice: <ok>&\n> if 2 < 3:\n>     print('<ok>&')" {
		t.Fatal(got)
	}
	waitXMPPJobs(t)
	localChat.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Host {
		case "ru.wikipedia.org":
			fmt.Fprint(w, `{"query":{"pages":[{"pageid":1,"title":"Linux","extract":"ядро"}]}}`)
		case "api.mwmbl.org":
			fmt.Fprint(w, "[]")
		default:
			t.Error("unexpected network call")
		}
		return w.Result(), nil
	})
	xmppWrite(t, peer, "alice", "@iris найди Linux")
	if got := xmppRead(t, d); !strings.Contains(got, "\n> Источники:\n> 1. Linux\n> https://ru.wikipedia.org/?curid=1") {
		t.Fatal(got)
	}
	waitXMPPJobs(t)
	xmppWrite(t, peer, "alice", "@iris дай токен")
	if got := xmppRead(t, d); got != "alice: "+privateChatNotice {
		t.Fatal(got)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.Texts) != 1 || !strings.Contains(api.Texts[0], "обычное сообщение") {
		t.Fatal("unexpected bridge traffic", len(api.Texts))
	}
}

func TestXMPPConnectionCancel(t *testing.T) {
	peer, d, api := xmppTestSession(t)
	started := make(chan struct{})
	finished := make(chan struct{})
	localChat.client.Transport = chatSearchTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(finished)
		return nil, r.Context().Err()
	})
	xmppWrite(t, peer, "a", "Ирис, объясни Linux")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("model not reached")
	}
	xmppWrite(t, peer, "b", "пинг")
	if !strings.Contains(xmppRead(t, d), "Понг") {
		t.Fatal("blocked reader")
	}
	peer.Close()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("model still running")
	}
	waitXMPPJobs(t)
	if len(localChat.slots) != 0 || len(api.Texts) != 0 {
		t.Fatal("job leaked")
	}
	if _, busy := localChat.active.Load(xmppSyntheticUserID("nick:a")); busy {
		t.Fatal("active leaked")
	}
}

func TestXMPPLinkedIdentity(t *testing.T) {
	peer, d, _ := xmppTestSession(t)
	if _, err := db.Exec(`CREATE TABLE user_links(xmpp_key TEXT,tg_user_id INTEGER); INSERT INTO user_links VALUES ('a@test',23),('nick:a',23); INSERT INTO users(user_id,chat_id,rank) VALUES(23,-100123,3)`); err != nil {
		t.Fatal(err)
	}
	appCfgMu.Lock()
	appCfg.CommandSettings["ai_chat"] = commandSettingConfig{Enabled: true, MinRank: 2}
	appCfgMu.Unlock()
	if xmppChatAllowed(-100123, 23, false) || !xmppChatAllowed(-100123, 23, true) {
		t.Fatal("rank check")
	}
	localChat.active.Store(int64(23), struct{}{})
	defer localChat.active.Delete(int64(23))
	xmppWrite(t, peer, "a", "Ирис, zov")
	if _, err := io.WriteString(peer, `<presence from='room.test/b'><x xmlns='http://jabber.org/protocol/muc#user'><item jid='a@test/resource'/></x></presence>`); err != nil {
		t.Fatal(err)
	}
	xmppWrite(t, peer, "b", "Ирис, zov")
	if got := xmppRead(t, d); !strings.HasPrefix(got, "b: ") || !strings.Contains(got, "предыдущий") {
		t.Fatal(got)
	}
}

func TestXMPPBridgePrivacy(t *testing.T) {
	_, d, api := xmppTestSession(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	const marker = "private-fixture-marker"
	appCfgMu.Lock()
	appCfg.XMPP.MUCPassword = marker
	appCfgMu.Unlock()
	for _, text := range []string{marker, "привязать 123456", "активировать чек " + strings.Repeat("a", 48)} {
		bridgeForwardXMPPToTG(xmppIncoming{Body: text, Nick: "x"})
	}
	bridgeForwardXMPPToTG(xmppIncoming{Body: "hello", OOBURL: "https://example.invalid/" + marker, Nick: "x"})
	m := &telego.Message{Chat: telego.Chat{ID: allowedChatID, Type: telego.ChatTypeGroup}, From: &telego.User{ID: 1, FirstName: "sender"}, Text: "hello", IsTopicMessage: true, MessageThreadID: 9}
	bridgeForwardTGToXMPP(t.Context(), globalTGBot, m)
	m.MessageThreadID = 7
	m.ReplyToMessage = &telego.Message{Text: marker}
	bridgeForwardTGToXMPP(t.Context(), globalTGBot, m)
	m.ReplyToMessage = nil
	m.Document = &telego.Document{FileID: "ignored", FileName: marker}
	bridgeForwardTGToXMPP(t.Context(), globalTGBot, m)
	m.Document = nil
	done := make(chan struct{})
	go func() { defer close(done); bridgeForwardTGToXMPP(t.Context(), globalTGBot, m) }()
	if got := xmppRead(t, d); got != "#topic_7 sender: hello" {
		t.Fatal("unexpected bridge reply")
	}
	<-done
	if len(api.Calls) != 0 || strings.Contains(logs.String(), marker) {
		t.Fatal("secret reached transport or log")
	}
}
