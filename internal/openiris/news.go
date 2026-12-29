package openiris

import (
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

type newsConfig struct {
	Enabled     bool
	RSSURL      string
	PollSeconds int
	TGThreadID  int
	XMPPEnabled bool
}

type rssFeed struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	GUID        string `xml:"guid"`
	Description string `xml:"description"`
}

func defaultNewsConfig() newsConfig {
	return newsConfig{
		Enabled:     false,
		RSSURL:      "https://www.opennet.ru/opennews/opennews_all_utf.rss",
		PollSeconds: 300,
		TGThreadID:  409,
		XMPPEnabled: true,
	}
}

func startNewsWorker(bot *telego.Bot, cfg newsConfig) {
	if !cfg.Enabled {
		return
	}
	if cfg.RSSURL == "" {
		cfg.RSSURL = "https://www.opennet.ru/opennews/opennews_all_utf.rss"
	}
	if cfg.PollSeconds <= 0 {
		cfg.PollSeconds = 300
	}
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS news_seen (guid TEXT PRIMARY KEY, seen_at TEXT)`)

	go func() {
		var seenCount int
		_ = db.QueryRow("SELECT COUNT(*) FROM news_seen").Scan(&seenCount)
		firstRun := (seenCount == 0)

		log.Printf("news: started rss=%s thread=%d xmpp=%v poll=%ds", cfg.RSSURL, cfg.TGThreadID, cfg.XMPPEnabled, cfg.PollSeconds)
		checkOpenNetFeed(bot, cfg, firstRun)

		ticker := time.NewTicker(time.Duration(cfg.PollSeconds) * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			checkOpenNetFeed(bot, cfg, false)
		}
	}()
}

func fetchOpenNetFeed(rssURL string) ([]rssItem, error) {
	req, err := http.NewRequest(http.MethodGet, rssURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "openiris-news/1.0")
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	var feed rssFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, err
	}
	return feed.Channel.Items, nil
}

func isNewsSeen(guid string) bool {
	var exists int
	err := db.QueryRow("SELECT 1 FROM news_seen WHERE guid = ?", guid).Scan(&exists)
	return err == nil && exists == 1
}

func markNewsSeen(guid string) {
	_, _ = db.Exec("INSERT OR IGNORE INTO news_seen (guid, seen_at) VALUES (?, ?)", guid, time.Now().Format(time.RFC3339))
}

func checkOpenNetFeed(bot *telego.Bot, cfg newsConfig, firstRun bool) {
	items, err := fetchOpenNetFeed(cfg.RSSURL)
	if err != nil {
		log.Printf("news: rss fetch failed: %v", err)
		return
	}
	if len(items) == 0 {
		return
	}

	if firstRun {
		for i := len(items) - 1; i >= 0; i-- {
			guid := strings.TrimSpace(items[i].GUID)
			if guid == "" {
				guid = strings.TrimSpace(items[i].Link)
			}
			if guid != "" {
				markNewsSeen(guid)
			}
		}
		log.Printf("news: seeded %d existing items", len(items))
		return
	}

	for i := len(items) - 1; i >= 0; i-- {
		item := items[i]
		guid := strings.TrimSpace(item.GUID)
		if guid == "" {
			guid = strings.TrimSpace(item.Link)
		}
		if guid == "" || isNewsSeen(guid) {
			continue
		}
		if postNewsItem(bot, cfg, item) {
			markNewsSeen(guid)
			time.Sleep(2 * time.Second)
		}
	}
}

func postNewsItem(bot *telego.Bot, cfg newsConfig, item rssItem) bool {
	title := strings.TrimSpace(item.Title)
	desc := strings.TrimSpace(item.Description)
	link := strings.TrimSpace(item.Link)
	if len([]rune(desc)) > 1500 {
		r := []rune(desc)
		desc = string(r[:1500]) + "..."
	}

	tgSuccess := true
	if bot != nil && allowedChatID != 0 {
		htmlText := fmt.Sprintf(
			"<b>%s</b>\n\n%s\n\n<a href=\"%s\">OpenNET</a>",
			html.EscapeString(title),
			html.EscapeString(desc),
			html.EscapeString(link),
		)
		params := &telego.SendMessageParams{
			ChatID:    telego.ChatID{ID: allowedChatID},
			Text:      htmlText,
			ParseMode: telego.ModeHTML,
		}
		if cfg.TGThreadID > 0 {
			params.MessageThreadID = cfg.TGThreadID
		}
		if _, err := bot.SendMessage(params); err != nil {
			log.Printf("news: tg send failed: %v", err)
			tgSuccess = false
		}
	}

	if cfg.XMPPEnabled && globalXMPPClient != nil && tgSuccess {
		xmppText := fmt.Sprintf("📰 #news %s\n\n%s\n\n%s", title, desc, link)
		if err := globalXMPPClient.SendRoom(xmppText); err != nil {
			log.Printf("news: xmpp send failed: %v", err)
		}
	}

	if tgSuccess {
		log.Printf("news: posted %s", title)
	}
	return tgSuccess
}
