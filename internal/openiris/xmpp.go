package openiris

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type xmppConfig struct {
	Enabled     bool
	JID         string
	Password    string
	MUCRoom     string
	MUCPassword string
	Nick        string
	Host        string
	Port        int
}

type xmppMember struct {
	Nick        string
	BareJID     string
	Role        string
	Affiliation string
}

type xmppIncoming struct {
	Room    string
	Nick    string
	BareJID string
	Body    string
	OOBURL  string
}

type xmppUploadSlot struct {
	putURL  string
	getURL  string
	headers map[string]string
	err     error
}

type xmppClient struct {
	cfg xmppConfig

	user   string
	domain string
	host   string
	port   int
	room   string
	nick   string

	mu           sync.Mutex
	conn         net.Conn
	ready        bool
	iqSeq        atomic.Uint64
	members      map[string]xmppMember
	uploadDomain string
	pendingSlots map[string]chan xmppUploadSlot
	omemo        *omemoHandle

	stopCh chan struct{}
	onMsg  func(xmppIncoming)
}

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)

func stripHTMLForXMPP(input string) string {
	replaced := strings.ReplaceAll(input, "<br>", "\n")
	replaced = strings.ReplaceAll(replaced, "<br/>", "\n")
	replaced = strings.ReplaceAll(replaced, "<br />", "\n")
	stripped := htmlTagRe.ReplaceAllString(replaced, "")
	return strings.TrimSpace(html.UnescapeString(stripped))
}

func xmppSyntheticUserID(key string) int64 {
	sum := sha256.Sum256([]byte("xmpp:" + strings.ToLower(strings.TrimSpace(key))))
	raw := binary.BigEndian.Uint64(sum[:8]) & 0x3FFFFFFFFFFFFFFF
	if raw == 0 {
		raw = 1
	}
	return -int64(raw)
}

func normalizeXMPPRoom(raw string) string {
	room := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(room), "xmpp:") {
		room = room[5:]
	}
	if idx := strings.IndexByte(room, '?'); idx >= 0 {
		room = room[:idx]
	}
	return strings.TrimSpace(room)
}

func newXMPPClient(cfg xmppConfig, onMsg func(xmppIncoming)) (*xmppClient, error) {
	bare := strings.TrimSpace(cfg.JID)
	if idx := strings.IndexByte(bare, '/'); idx >= 0 {
		bare = bare[:idx]
	}
	parts := strings.SplitN(bare, "@", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("invalid xmpp jid: %q", cfg.JID)
	}
	room := normalizeXMPPRoom(cfg.MUCRoom)
	if room == "" {
		return nil, fmt.Errorf("xmpp muc-room is required")
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		host = parts[1]
	}
	port := cfg.Port
	if port <= 0 {
		port = 5222
	}
	nick := strings.TrimSpace(cfg.Nick)
	if nick == "" {
		nick = "openiris"
	}
	return &xmppClient{
		cfg:     cfg,
		user:    parts[0],
		domain:  parts[1],
		host:    host,
		port:    port,
		room:         room,
		nick:         nick,
		members:      make(map[string]xmppMember),
		pendingSlots: make(map[string]chan xmppUploadSlot),
		omemo:        newOmemoHandle("omemo_iris.db"),
		stopCh:       make(chan struct{}),
		onMsg:        onMsg,
	}, nil
}

func (c *xmppClient) Start() {
	go c.runLoop()
}

func (c *xmppClient) Stop() {
	select {
	case <-c.stopCh:
	default:
		close(c.stopCh)
	}
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	if c.omemo != nil {
		c.omemo.Close()
		c.omemo = nil
	}
	c.ready = false
	c.mu.Unlock()
}

func (c *xmppClient) MemberByNick(nick string) (xmppMember, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if member, ok := c.members[nick]; ok {
		return member, true
	}
	low := strings.ToLower(strings.TrimSpace(nick))
	for k, member := range c.members {
		if strings.ToLower(k) == low {
			return member, true
		}
	}
	return xmppMember{}, false
}

func (c *xmppClient) sendRaw(data string) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return fmt.Errorf("xmpp not connected")
	}
	_, err := io.WriteString(conn, data)
	return err
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (c *xmppClient) SendRoom(text string) error {
	clean := stripHTMLForXMPP(text)
	if clean == "" {
		return nil
	}
	stanza := fmt.Sprintf("<message type='groupchat' to='%s'><body>%s</body></message>", xmlEsc(c.room), xmlEsc(clean))
	return c.sendRaw(stanza)
}

func (c *xmppClient) SendRoomOOB(url string) error {
	u := strings.TrimSpace(url)
	if u == "" {
		return nil
	}
	stanza := fmt.Sprintf(
		"<message type='groupchat' to='%s'><body>%s</body><x xmlns='jabber:x:oob'><url>%s</url></x></message>",
		xmlEsc(c.room), xmlEsc(u), xmlEsc(u),
	)
	return c.sendRaw(stanza)
}

func (c *xmppClient) UploadFile(filename, contentType string, data []byte) (string, error) {
	c.mu.Lock()
	domain := c.uploadDomain
	ready := c.ready
	c.mu.Unlock()
	if !ready || domain == "" {
		return "", fmt.Errorf("http upload service not discovered")
	}

	reqID := fmt.Sprintf("up_%d", c.iqSeq.Add(1))
	ch := make(chan xmppUploadSlot, 1)
	c.mu.Lock()
	c.pendingSlots[reqID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pendingSlots, reqID)
		c.mu.Unlock()
	}()

	iq := fmt.Sprintf(
		"<iq type='get' to='%s' id='%s'><request xmlns='urn:xmpp:http:upload:0' filename='%s' size='%d' content-type='%s'/></iq>",
		xmlEsc(domain), reqID, xmlEsc(filename), len(data), xmlEsc(contentType),
	)
	if err := c.sendRaw(iq); err != nil {
		return "", err
	}

	var slot xmppUploadSlot
	select {
	case slot = <-ch:
	case <-time.After(15 * time.Second):
		return "", fmt.Errorf("upload slot timeout")
	}
	if slot.err != nil {
		return "", slot.err
	}

	httpReq, err := http.NewRequest(http.MethodPut, slot.putURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	httpReq.ContentLength = int64(len(data))
	httpReq.Header.Set("Content-Type", contentType)
	for k, v := range slot.headers {
		httpReq.Header.Set(k, v)
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("http upload PUT failed: %s", resp.Status)
	}
	return slot.getURL, nil
}

func (c *xmppClient) Kick(nick, reason string) error {
	return c.setMUCRole(nick, "none", reason)
}

func (c *xmppClient) Mute(nick, reason string) error {
	return c.setMUCRole(nick, "visitor", reason)
}

func (c *xmppClient) Unmute(nick string) error {
	return c.setMUCRole(nick, "participant", "")
}

func (c *xmppClient) Ban(bareJID, reason string) error {
	return c.setMUCAffiliation(bareJID, "outcast", reason)
}

func (c *xmppClient) Unban(bareJID string) error {
	return c.setMUCAffiliation(bareJID, "none", "")
}

func (c *xmppClient) setMUCRole(nick, role, reason string) error {
	id := fmt.Sprintf("mod_%d", c.iqSeq.Add(1))
	reasonXML := ""
	if strings.TrimSpace(reason) != "" {
		reasonXML = fmt.Sprintf("<reason>%s</reason>", xmlEsc(reason))
	}
	stanza := fmt.Sprintf(
		"<iq type='set' to='%s' id='%s'><query xmlns='http://jabber.org/protocol/muc#admin'><item nick='%s' role='%s'>%s</item></query></iq>",
		xmlEsc(c.room), id, xmlEsc(nick), xmlEsc(role), reasonXML,
	)
	return c.sendRaw(stanza)
}

func (c *xmppClient) setMUCAffiliation(bareJID, affiliation, reason string) error {
	id := fmt.Sprintf("mod_%d", c.iqSeq.Add(1))
	reasonXML := ""
	if strings.TrimSpace(reason) != "" {
		reasonXML = fmt.Sprintf("<reason>%s</reason>", xmlEsc(reason))
	}
	stanza := fmt.Sprintf(
		"<iq type='set' to='%s' id='%s'><query xmlns='http://jabber.org/protocol/muc#admin'><item jid='%s' affiliation='%s'>%s</item></query></iq>",
		xmlEsc(c.room), id, xmlEsc(bareJID), xmlEsc(affiliation), reasonXML,
	)
	return c.sendRaw(stanza)
}

func (c *xmppClient) runLoop() {
	for {
		select {
		case <-c.stopCh:
			return
		default:
		}
		if err := c.connectAndServe(); err != nil {
			log.Printf("xmpp: %v; reconnecting in 5s", err)
		}
		c.mu.Lock()
		c.ready = false
		if c.conn != nil {
			_ = c.conn.Close()
			c.conn = nil
		}
		c.mu.Unlock()

		select {
		case <-c.stopCh:
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (c *xmppClient) openStream() error {
	hdr := fmt.Sprintf(
		"<?xml version='1.0'?><stream:stream to='%s' xmlns='jabber:client' xmlns:stream='http://etherx.jabber.org/streams' version='1.0'>",
		xmlEsc(c.domain),
	)
	return c.sendRaw(hdr)
}

func pbkdf2SHA1(password, salt []byte, iter, keyLen int) []byte {
	numBlocks := (keyLen + sha1.Size - 1) / sha1.Size
	out := make([]byte, 0, numBlocks*sha1.Size)
	var blockIdx [4]byte
	for block := 1; block <= numBlocks; block++ {
		binary.BigEndian.PutUint32(blockIdx[:], uint32(block))
		mac := hmac.New(sha1.New, password)
		mac.Write(salt)
		mac.Write(blockIdx[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha1.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func hmacSHA1(key, msg []byte) []byte {
	mac := hmac.New(sha1.New, key)
	mac.Write(msg)
	return mac.Sum(nil)
}

func xmlAttr(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (c *xmppClient) connectAndServe() error {
	addr := net.JoinHostPort(c.host, strconv.Itoa(c.port))
	conn, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}
	c.mu.Lock()
	c.conn = conn
	c.members = make(map[string]xmppMember)
	c.mu.Unlock()

	if err := c.openStream(); err != nil {
		return err
	}

	decoder := xml.NewDecoder(conn)
	state := "init"
	hasStartTLS := false
	hasSCRAM := false
	hasPlain := false
	scramNonce := ""
	scramBare := ""

	depth := 0
	stanzaName := ""
	stanzaType := ""
	stanzaFrom := ""
	stanzaID := ""
	inBody := false
	inDelay := false
	inOOB := false
	inOOBURL := false
	inMech := false
	bodyBuf := ""
	oobBuf := ""
	mechBuf := ""
	challengeBuf := ""
	jidBuf := ""
	inJID := false
	curSlot := xmppUploadSlot{}
	inPutHeader := false
	curHdrName := ""
	curHdrVal := ""
	inEncrypted := false
	inOmemoKey := false
	inOmemoIV := false
	inOmemoPayload := false
	omemoSID := uint32(0)
	omemoKeyMatch := false
	omemoKeyPrekey := false
	omemoKeyBuf := ""
	omemoIVBuf := ""
	omemoPayloadBuf := ""
	omemoNS := ""
	omemoRIDs := []string{}
	pepDevices := []uint32{}

	pingDone := make(chan struct{})
	defer close(pingDone)
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-pingDone:
				return
			case <-c.stopCh:
				return
			case <-ticker.C:
				c.mu.Lock()
				isReady := c.ready
				c.mu.Unlock()
				if isReady {
					id := fmt.Sprintf("ping_%d", c.iqSeq.Add(1))
					_ = c.sendRaw(fmt.Sprintf("<iq type='get' to='%s' id='%s'><ping xmlns='urn:xmpp:ping'/></iq>", xmlEsc(c.domain), id))
				}
			}
		}
	}()

	for {
		tok, err := decoder.Token()
		if err != nil {
			return err
		}
		switch elem := tok.(type) {
		case xml.StartElement:
			depth++
			local := elem.Name.Local
			if local == "stream" {
				hasStartTLS, hasSCRAM, hasPlain = false, false, false
				continue
			}
			if depth == 2 {
				stanzaName = local
				stanzaType = xmlAttr(elem, "type")
				stanzaFrom = xmlAttr(elem, "from")
				stanzaID = xmlAttr(elem, "id")
				bodyBuf, mechBuf, challengeBuf, jidBuf = "", "", "", ""
				oobBuf = ""
				inDelay = false
				inOOB, inOOBURL = false, false
				inEncrypted, inOmemoKey, inOmemoIV, inOmemoPayload = false, false, false, false
				omemoSID, omemoKeyMatch, omemoKeyPrekey = 0, false, false
				omemoKeyBuf, omemoIVBuf, omemoPayloadBuf, omemoNS = "", "", "", ""
				omemoRIDs = omemoRIDs[:0]
				if stanzaID == "omemo_dl_get" {
					pepDevices = pepDevices[:0]
				}
				if strings.HasPrefix(stanzaID, "up_") {
					curSlot = xmppUploadSlot{headers: make(map[string]string)}
				}
				continue
			}
			switch stanzaName {
			case "features":
				if local == "starttls" {
					hasStartTLS = true
				} else if local == "mechanism" {
					inMech = true
					mechBuf = ""
				}
			case "message":
				if local == "body" {
					inBody = true
				} else if local == "delay" || (local == "x" && xmlAttr(elem, "xmlns") == "jabber:x:delay") {
					inDelay = true
				} else if local == "x" && xmlAttr(elem, "xmlns") == "jabber:x:oob" {
					inOOB = true
				} else if inOOB && local == "url" {
					inOOBURL = true
					oobBuf = ""
				} else if local == "encrypted" && (elem.Name.Space == "eu.siacs.conversations.axolotl" || elem.Name.Space == "urn:xmpp:omemo:2") {
					inEncrypted = true
					omemoNS = elem.Name.Space
				} else if inEncrypted && local == "header" {
					if sid, err := strconv.ParseUint(xmlAttr(elem, "sid"), 10, 32); err == nil {
						omemoSID = uint32(sid)
					}
				} else if inEncrypted && local == "key" {
					ridStr := xmlAttr(elem, "rid")
					if ridStr != "" {
						omemoRIDs = append(omemoRIDs, ridStr)
						if c.omemo != nil {
							if rid, err := strconv.ParseUint(ridStr, 10, 32); err == nil && uint32(rid) == c.omemo.DeviceID() {
								inOmemoKey = true
								omemoKeyMatch = true
								omemoKeyBuf = ""
								pk := xmlAttr(elem, "prekey")
								omemoKeyPrekey = (pk == "true" || pk == "1")
							}
						}
					}
				} else if inEncrypted && local == "iv" {
					inOmemoIV = true
					omemoIVBuf = ""
				} else if inEncrypted && local == "payload" {
					inOmemoPayload = true
					omemoPayloadBuf = ""
				}
			case "presence":
				if local == "item" {
					if slash := strings.IndexByte(stanzaFrom, '/'); slash >= 0 {
						nick := stanzaFrom[slash+1:]
						c.mu.Lock()
						m := c.members[nick]
						m.Nick = nick
						if j := xmlAttr(elem, "jid"); j != "" {
							if s := strings.IndexByte(j, '/'); s >= 0 {
								j = j[:s]
							}
							m.BareJID = j
						}
						if r := xmlAttr(elem, "role"); r != "" {
							m.Role = r
						}
						if a := xmlAttr(elem, "affiliation"); a != "" {
							m.Affiliation = a
						}
						if stanzaType == "unavailable" {
							delete(c.members, nick)
						} else {
							c.members[nick] = m
						}
						c.mu.Unlock()
					}
				} else if stanzaType == "error" && elem.Name.Space == "urn:ietf:params:xml:ns:xmpp-stanzas" {
					log.Printf("xmpp: presence error from %s: %s", stanzaFrom, local)
				}
			case "iq":
				if local == "jid" {
					inJID = true
				} else if stanzaID == "omemo_dl_get" && local == "device" {
					if devID, err := strconv.ParseUint(xmlAttr(elem, "id"), 10, 32); err == nil {
						pepDevices = append(pepDevices, uint32(devID))
					}
				} else if stanzaID == "disco_items_1" && local == "item" {
					if jid := xmlAttr(elem, "jid"); jid != "" {
						_ = c.sendRaw(fmt.Sprintf(
							"<iq type='get' to='%s' id='disco_info_%s'><query xmlns='http://jabber.org/protocol/disco#info'/></iq>",
							xmlEsc(jid), xmlEsc(jid),
						))
					}
				} else if strings.HasPrefix(stanzaID, "disco_info_") && local == "feature" {
					if xmlAttr(elem, "var") == "urn:xmpp:http:upload:0" {
						c.mu.Lock()
						c.uploadDomain = stanzaFrom
						c.mu.Unlock()
						log.Printf("xmpp: discovered http upload (xep-0363): %s", stanzaFrom)
					}
				} else if strings.HasPrefix(stanzaID, "up_") {
					switch local {
					case "put":
						curSlot.putURL = xmlAttr(elem, "url")
					case "get":
						curSlot.getURL = xmlAttr(elem, "url")
					case "header":
						inPutHeader = true
						curHdrName = xmlAttr(elem, "name")
						curHdrVal = ""
					}
				}
			}
		case xml.CharData:
			text := string(elem)
			switch {
			case inMech:
				mechBuf += text
			case stanzaName == "challenge":
				challengeBuf += text
			case inBody:
				bodyBuf += text
			case inOOBURL:
				oobBuf += text
			case inOmemoKey:
				omemoKeyBuf += text
			case inOmemoIV:
				omemoIVBuf += text
			case inOmemoPayload:
				omemoPayloadBuf += text
			case inJID:
				jidBuf += text
			case inPutHeader:
				curHdrVal += text
			}
		case xml.EndElement:
			local := elem.Name.Local
			if local == "mechanism" && inMech {
				inMech = false
				if mechBuf == "SCRAM-SHA-1" {
					hasSCRAM = true
				} else if mechBuf == "PLAIN" {
					hasPlain = true
				}
			} else if local == "body" {
				inBody = false
			} else if local == "url" {
				inOOBURL = false
			} else if local == "x" {
				inOOB = false
			} else if local == "key" {
				inOmemoKey = false
			} else if local == "iv" {
				inOmemoIV = false
			} else if local == "payload" {
				inOmemoPayload = false
			} else if local == "jid" {
				inJID = false
			} else if local == "header" && inPutHeader {
				inPutHeader = false
				if curHdrName != "" && curSlot.headers != nil {
					curSlot.headers[curHdrName] = curHdrVal
				}
			}

			if depth == 2 {
				switch stanzaName {
				case "features":
					if state == "init" && hasStartTLS {
						state = "starttls"
						if err := c.sendRaw("<starttls xmlns='urn:ietf:params:xml:ns:xmpp-tls'/>"); err != nil {
							return err
						}
					} else if state == "tls" || state == "init" {
						if hasSCRAM {
							rawNonce := make([]byte, 18)
							_, _ = rand.Read(rawNonce)
							scramNonce = base64.StdEncoding.EncodeToString(rawNonce)
							scramBare = fmt.Sprintf("n=%s,r=%s", c.user, scramNonce)
							first := "n,," + scramBare
							b64 := base64.StdEncoding.EncodeToString([]byte(first))
							state = "scram_first"
							if err := c.sendRaw(fmt.Sprintf("<auth xmlns='urn:ietf:params:xml:ns:xmpp-sasl' mechanism='SCRAM-SHA-1'>%s</auth>", b64)); err != nil {
								return err
							}
						} else if hasPlain {
							payload := append([]byte{0}, []byte(c.user)...)
							payload = append(payload, 0)
							payload = append(payload, []byte(c.cfg.Password)...)
							b64 := base64.StdEncoding.EncodeToString(payload)
							state = "plain"
							if err := c.sendRaw(fmt.Sprintf("<auth xmlns='urn:ietf:params:xml:ns:xmpp-sasl' mechanism='PLAIN'>%s</auth>", b64)); err != nil {
								return err
							}
						} else {
							return fmt.Errorf("no supported SASL mechanism")
						}
					} else if state == "authed" {
						state = "bind"
						if err := c.sendRaw("<iq type='set' id='bind_1'><bind xmlns='urn:ietf:params:xml:ns:xmpp-bind'/></iq>"); err != nil {
							return err
						}
					}
				case "proceed":
					if state == "starttls" {
						tlsConn := tls.Client(conn, &tls.Config{ServerName: c.domain})
						if err := tlsConn.Handshake(); err != nil {
							return fmt.Errorf("tls handshake: %w", err)
						}
						conn = tlsConn
						c.mu.Lock()
						c.conn = tlsConn
						c.mu.Unlock()
						state = "tls"
						decoder = xml.NewDecoder(conn)
						depth = 0
						stanzaName = ""
						if err := c.openStream(); err != nil {
							return err
						}
						continue
					}
				case "challenge":
					if state == "scram_first" {
						raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(challengeBuf))
						if err != nil {
							return fmt.Errorf("scram decode: %w", err)
						}
						sFirst := string(raw)
						var rVal, sB64 string
						iter := 0
						for _, tok := range strings.Split(sFirst, ",") {
							if strings.HasPrefix(tok, "r=") {
								rVal = tok[2:]
							} else if strings.HasPrefix(tok, "s=") {
								sB64 = tok[2:]
							} else if strings.HasPrefix(tok, "i=") {
								iter, _ = strconv.Atoi(tok[2:])
							}
						}
						if !strings.HasPrefix(rVal, scramNonce) || iter <= 0 {
							return fmt.Errorf("invalid scram challenge")
						}
						salt, err := base64.StdEncoding.DecodeString(sB64)
						if err != nil {
							return fmt.Errorf("scram salt: %w", err)
						}
						salted := pbkdf2SHA1([]byte(c.cfg.Password), salt, iter, sha1.Size)
						clientKey := hmacSHA1(salted, []byte("Client Key"))
						storedKey := sha1.Sum(clientKey)
						cFinalNoProof := "c=biws,r=" + rVal
						authMsg := scramBare + "," + sFirst + "," + cFinalNoProof
						clientSig := hmacSHA1(storedKey[:], []byte(authMsg))
						proof := make([]byte, len(clientKey))
						for i := range proof {
							proof[i] = clientKey[i] ^ clientSig[i]
						}
						cFinal := cFinalNoProof + ",p=" + base64.StdEncoding.EncodeToString(proof)
						b64 := base64.StdEncoding.EncodeToString([]byte(cFinal))
						state = "scram_final"
						if err := c.sendRaw(fmt.Sprintf("<response xmlns='urn:ietf:params:xml:ns:xmpp-sasl'>%s</response>", b64)); err != nil {
							return err
						}
					}
				case "success":
					state = "authed"
					decoder = xml.NewDecoder(conn)
					depth = 0
					stanzaName = ""
					if err := c.openStream(); err != nil {
						return err
					}
					continue
				case "failure":
					return fmt.Errorf("xmpp SASL auth failed")
				case "iq":
					if stanzaID == "bind_1" && stanzaType == "result" {
						log.Printf("xmpp: bound jid %s", jidBuf)
						state = "session"
						_ = c.sendRaw("<iq type='set' id='sess_1'><session xmlns='urn:ietf:params:xml:ns:xmpp-session'/></iq>")
					} else if stanzaID == "sess_1" {
						state = "ready"
						c.mu.Lock()
						c.ready = true
						c.mu.Unlock()
						_ = c.sendRaw("<presence/>")
						pwXML := ""
						if c.cfg.MUCPassword != "" {
							pwXML = fmt.Sprintf("<password>%s</password>", xmlEsc(c.cfg.MUCPassword))
						}
						_ = c.sendRaw(fmt.Sprintf(
							"<presence to='%s/%s'><x xmlns='http://jabber.org/protocol/muc'>%s<history maxchars='0'/></x></presence>",
							xmlEsc(c.room), xmlEsc(c.nick), pwXML,
						))
						_ = c.sendRaw(fmt.Sprintf(
							"<iq type='get' to='%s' id='disco_items_1'><query xmlns='http://jabber.org/protocol/disco#items'/></iq>",
							xmlEsc(c.domain),
						))
						if c.omemo != nil {
							if bundleIQ := c.omemo.BuildBundleIQ("omemo_bundle_pub"); bundleIQ != "" {
								_ = c.sendRaw(bundleIQ)
							}
							_ = c.sendRaw(
								"<iq type='get' id='omemo_dl_get'><pubsub xmlns='http://jabber.org/protocol/pubsub'><items node='eu.siacs.conversations.axolotl.devicelist'/></pubsub></iq>",
							)
						}
						log.Printf("xmpp: joined %s as %s", c.room, c.nick)
					} else if stanzaID == "omemo_dl_get" && c.omemo != nil {
						if dlIQ := c.omemo.BuildDevicelistIQ("omemo_dl_pub", pepDevices); dlIQ != "" {
							_ = c.sendRaw(dlIQ)
							log.Printf("xmpp: omemo published devicelist (device_id=%d)", c.omemo.DeviceID())
						}
					} else if stanzaID == "omemo_bundle_pub" {
						log.Printf("xmpp: omemo bundle publish: %s", stanzaType)
					} else if stanzaID == "omemo_dl_pub" {
						log.Printf("xmpp: omemo devicelist publish: %s", stanzaType)
					} else if strings.HasPrefix(stanzaID, "up_") {
						c.mu.Lock()
						ch := c.pendingSlots[stanzaID]
						c.mu.Unlock()
						if ch != nil {
							if stanzaType == "result" && curSlot.putURL != "" && curSlot.getURL != "" {
								ch <- curSlot
							} else {
								ch <- xmppUploadSlot{err: fmt.Errorf("upload slot rejected (%s)", stanzaType)}
							}
						}
					} else if stanzaType == "error" && strings.HasPrefix(stanzaID, "mod_") {
						log.Printf("xmpp: moderation IQ %s returned error from %s", stanzaID, stanzaFrom)
					}
				case "message":
					if stanzaType == "groupchat" && !inDelay {
						if slash := strings.IndexByte(stanzaFrom, '/'); slash >= 0 {
							room := stanzaFrom[:slash]
							nick := stanzaFrom[slash+1:]
							if nick == "" || nick == c.nick {
								break
							}
							member, _ := c.MemberByNick(nick)
							if inEncrypted {
								if c.omemo == nil || !omemoKeyMatch || omemoPayloadBuf == "" {
									log.Printf("xmpp: omemo skipped (no key for rid=%d) from %s ns=%s sid=%d rids=[%s]",
										c.omemo.DeviceID(), stanzaFrom, omemoNS, omemoSID, strings.Join(omemoRIDs, ","))
									_ = c.SendRoom(fmt.Sprintf("%s: pls add me on contact! ):<", nick))
								} else if member.BareJID == "" {
									log.Printf("xmpp: omemo skipped (unknown bare jid) for %s", nick)
								} else if plaintext, ok := c.omemo.Decrypt(member.BareJID, omemoSID, omemoKeyBuf, omemoKeyPrekey, omemoIVBuf, omemoPayloadBuf); ok {
									log.Printf("xmpp: omemo decrypted message from %s", nick)
									if c.onMsg != nil && strings.TrimSpace(plaintext) != "" {
										c.onMsg(xmppIncoming{
											Room:    room,
											Nick:    nick,
											BareJID: member.BareJID,
											Body:    strings.TrimSpace(plaintext),
											OOBURL:  strings.TrimSpace(oobBuf),
										})
									}
								}
							} else if (strings.TrimSpace(bodyBuf) != "" || strings.TrimSpace(oobBuf) != "") && c.onMsg != nil {
								c.onMsg(xmppIncoming{
									Room:    room,
									Nick:    nick,
									BareJID: member.BareJID,
									Body:    strings.TrimSpace(bodyBuf),
									OOBURL:  strings.TrimSpace(oobBuf),
								})
							}
						}
					}
				}
				stanzaName = ""
			}
			depth--
		}
	}
}
