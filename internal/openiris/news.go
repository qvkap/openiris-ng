package openiris

import (
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

const (
	defaultOpenNetRSSURL = "https://www.opennet.ru/opennews/opennews_all_utf.rss"
	defaultLORRSSURL     = "https://www.linux.org.ru/section-rss.jsp?section=1"
)

var (
	newsTagsParagraphRE = regexp.MustCompile(`(?is)<p[^>]*class=["']?tags["']?[^>]*>.*?</p>`)
	newsCutLinkRE       = regexp.MustCompile(`(?is)\(\s*<a[^>]*>\s*читать дальше\.\.\.\s*</a>\s*\)`)
	newsBlockBreakRE    = regexp.MustCompile(`(?is)<\s*(?:br\s*/?|/p\s*|/div\s*|/ul\s*|/ol\s*|/li\s*)>`)
	newsListItemRE      = regexp.MustCompile(`(?is)<\s*li[^>]*>`)
	newsHTMLTagRE       = regexp.MustCompile(`(?s)<[^>]+>`)
	newsMultiNewlineRE  = regexp.MustCompile(`\n{3,}`)
)

type newsConfig struct {
	Enabled     bool
	RSSURL      string
	PollSeconds int
	TGThreadID  int
	XMPPEnabled bool
}

type newsFeedSource struct {
	Name string
	URL  string
	Host string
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
		RSSURL:      defaultOpenNetRSSURL,
		PollSeconds: 300,
		TGThreadID:  409,
		XMPPEnabled: true,
	}
}

func buildNewsSources(cfg newsConfig) []newsFeedSource {
	openNetURL := strings.TrimSpace(cfg.RSSURL)
	if openNetURL == "" {
		openNetURL = defaultOpenNetRSSURL
	}
	sources := []newsFeedSource{
		{
			Name: "OpenNET",
			URL:  openNetURL,
			Host: extractHost(openNetURL),
		},
		{
			Name: "Linux.org.ru",
			URL:  defaultLORRSSURL,
			Host: extractHost(defaultLORRSSURL),
		},
	}
	return sources
}

func extractHost(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www.")
}

func startNewsWorker(bot *telego.Bot, cfg newsConfig) {
	if !cfg.Enabled {
		return
	}
	if cfg.RSSURL == "" {
		cfg.RSSURL = defaultOpenNetRSSURL
	}
	if cfg.PollSeconds <= 0 {
		cfg.PollSeconds = 300
	}
	_, _ = db.Exec(`CREATE TABLE IF NOT EXISTS news_seen (guid TEXT PRIMARY KEY, seen_at TEXT)`)

	sources := buildNewsSources(cfg)

	go func() {
		for _, source := range sources {
			log.Printf("news: started source=%s rss=%s thread=%d xmpp=%v poll=%ds", source.Name, source.URL, cfg.TGThreadID, cfg.XMPPEnabled, cfg.PollSeconds)
			checkNewsFeed(bot, cfg, source, !isFeedSeeded(source))
		}

		ticker := time.NewTicker(time.Duration(cfg.PollSeconds) * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			for _, source := range sources {
				checkNewsFeed(bot, cfg, source, false)
			}
		}
	}()
}

func isFeedSeeded(source newsFeedSource) bool {
	if source.Host == "" {
		var count int
		_ = db.QueryRow("SELECT COUNT(*) FROM news_seen").Scan(&count)
		return count > 0
	}
	var count int
	_ = db.QueryRow("SELECT COUNT(*) FROM news_seen WHERE guid LIKE ?", "%"+source.Host+"%").Scan(&count)
	return count > 0
}

func fetchNewsFeed(rssURL string) ([]rssItem, error) {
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

func checkNewsFeed(bot *telego.Bot, cfg newsConfig, source newsFeedSource, firstRun bool) {
	items, err := fetchNewsFeed(source.URL)
	if err != nil {
		log.Printf("news: rss fetch failed (%s): %v", source.Name, err)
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
		log.Printf("news: seeded %d existing items (%s)", len(items), source.Name)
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
		if postNewsItem(bot, cfg, source, item) {
			markNewsSeen(guid)
			time.Sleep(2 * time.Second)
		}
	}
}

func cleanNewsDescription(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	if strings.Contains(text, "<") {
		text = newsTagsParagraphRE.ReplaceAllString(text, "")
		text = newsCutLinkRE.ReplaceAllString(text, "")
		text = newsListItemRE.ReplaceAllString(text, "• ")
		text = newsBlockBreakRE.ReplaceAllString(text, "\n")
		text = newsHTMLTagRE.ReplaceAllString(text, "")
	}
	text = html.UnescapeString(text)
	text = strings.ReplaceAll(text, "\u00a0", " ")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	text = strings.Join(lines, "\n")
	text = newsMultiNewlineRE.ReplaceAllString(text, "\n\n")
	text = strings.TrimSpace(text)
	if len([]rune(text)) > 1500 {
		r := []rune(text)
		text = string(r[:1500]) + "..."
	}
	return text
}

func postNewsItem(bot *telego.Bot, cfg newsConfig, source newsFeedSource, item rssItem) bool {
	title := strings.TrimSpace(html.UnescapeString(item.Title))
	desc := cleanNewsDescription(item.Description)
	link := strings.TrimSpace(item.Link)

	tgSuccess := true
	if bot != nil && allowedChatID != 0 {
		var htmlText string
		if desc != "" {
			htmlText = fmt.Sprintf(
				"<b>%s</b>\n\n%s\n\n<a href=\"%s\">%s</a>",
				html.EscapeString(title),
				html.EscapeString(desc),
				html.EscapeString(link),
				html.EscapeString(source.Name),
			)
		} else {
			htmlText = fmt.Sprintf(
				"<b>%s</b>\n\n<a href=\"%s\">%s</a>",
				html.EscapeString(title),
				html.EscapeString(link),
				html.EscapeString(source.Name),
			)
		}
		params := &telego.SendMessageParams{
			ChatID:    telego.ChatID{ID: allowedChatID},
			Text:      htmlText,
			ParseMode: telego.ModeHTML,
		}
		if cfg.TGThreadID > 0 {
			params.MessageThreadID = cfg.TGThreadID
		}
		if _, err := bot.SendMessage(params); err != nil {
			log.Printf("news: tg send failed (%s): %v", source.Name, err)
			tgSuccess = false
		}
	}

	if cfg.XMPPEnabled && globalXMPPClient != nil && tgSuccess {
		xmppText := fmt.Sprintf("📰 #news [%s] %s\n\n%s\n\n%s", source.Name, title, desc, link)
		if desc == "" {
			xmppText = fmt.Sprintf("📰 #news [%s] %s\n\n%s", source.Name, title, link)
		}
		if err := globalXMPPClient.SendRoom(xmppText); err != nil {
			log.Printf("news: xmpp send failed (%s): %v", source.Name, err)
		}
	}

	if tgSuccess {
		log.Printf("news: posted [%s] %s", source.Name, title)
	}
	return tgSuccess
}
