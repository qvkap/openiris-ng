package openiris

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type chatSearchHit struct{ title, summary, link string }

func (c *mentionChat) fetchSearch(ctx context.Context, endpoint string, result any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "OpenIris/1.0 (https://github.com/qvkap/openiris-ng)")
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result) == nil
}

type searchParts []struct{ Value string }

func (parts searchParts) text() string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Value)
	}
	return b.String()
}

func searchLine(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

// Search only on explicit request. Never fetch a result URL or pass a
// Telegram object, an attachment or a generated answer to either provider.
func (c *mentionChat) search(ctx context.Context, query string) string {
	if query == "" || utf16Len(query) > 300 || strings.ContainsAny(query, "\r\n") {
		return "Напиши запрос одной строкой до 300 символов: найди в интернете Linux."
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var web []struct {
		URL            string
		Title, Extract searchParts
	}
	var wiki struct {
		Query struct {
			Pages []struct {
				PageID         int
				Title, Extract string
			}
		}
	}
	q := url.QueryEscape(query)
	wikiDone := make(chan bool, 1)
	go func() {
		wikiDone <- c.fetchSearch(ctx, "https://ru.wikipedia.org/w/api.php?action=query&generator=search&gsrsearch="+q+"&gsrlimit=1&prop=extracts&exintro=1&explaintext=1&exchars=300&format=json&formatversion=2&utf8=1", &wiki)
	}()
	webOK := c.fetchSearch(ctx, "https://api.mwmbl.org/search/?s="+q, &web)
	wikiOK := <-wikiDone
	var hits []chatSearchHit
	if wikiOK && len(wiki.Query.Pages) > 0 {
		p := wiki.Query.Pages[0]
		if p.PageID > 0 {
			hits = append(hits, chatSearchHit{p.Title, p.Extract, fmt.Sprintf("https://ru.wikipedia.org/?curid=%d", p.PageID)})
		}
	}
	if webOK {
		seen := map[string]bool{}
		for _, row := range web {
			link, err := url.Parse(row.URL)
			if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Hostname() == "" || link.User != nil || len(row.URL) > 480 || strings.ContainsAny(row.URL, " \n\r\t") || seen[row.URL] {
				continue
			}
			title := row.Title.text()
			if strings.TrimSpace(title) == "" {
				continue
			}
			hits = append(hits, chatSearchHit{title, row.Extract.text(), row.URL})
			seen[row.URL] = true
			if len(hits) == 3 {
				break
			}
		}
	}
	if !webOK && !wikiOK {
		return "Поиск сейчас недоступен. Попробуй позже."
	}
	if len(hits) == 0 {
		return "Ничего не нашла. Попробуй другие ключевые слова."
	}
	var out strings.Builder
	for i, hit := range hits {
		fmt.Fprintf(&out, "%d. %s\n", i+1, searchLine(hit.title, 110))
		if summary := searchLine(hit.summary, 300); summary != "" {
			out.WriteString(summary + "\n")
		}
		out.WriteString(hit.link + "\n\n")
	}
	return strings.TrimSpace(out.String())
}
