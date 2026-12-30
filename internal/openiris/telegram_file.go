package openiris

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
)

// The local Telegram server can drop a connection before getFile replies.
// Isolate those calls from the polling pool and bound each attempt. Never
// retry a send or other operation that could have taken effect already.
type telegramCaller struct {
	ta.Caller
	files *http.Client
}

func newTelegramCaller() *telegramCaller {
	return &telegramCaller{Caller: ta.DefaultFastHTTPCaller, files: &http.Client{
		Timeout:       20 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *telegramCaller) Call(endpoint string, data *ta.RequestData) (*ta.Response, error) {
	if !strings.HasSuffix(endpoint, "/getFile") {
		return c.Caller.Call(endpoint, data)
	}
	resp, err := c.files.Post(endpoint, data.ContentType, bytes.NewReader(data.Buffer.Bytes()))
	if err != nil {
		return nil, errors.New("getFile connection failed")
	}
	defer resp.Body.Close()
	var result ta.Response
	if resp.StatusCode >= 500 || resp.StatusCode >= 300 && resp.StatusCode < 400 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || (!result.Ok && result.Error == nil) {
		return nil, errors.New("invalid getFile response")
	}
	return &result, nil
}

var errTelegramFileSize = errors.New("Telegram file exceeds size limit")

// The bridge and chat share the first lookup for this update only. Local
// Bot API paths can contain the token, so neither paths nor errors are logged.
type telegramAttachment struct {
	id     string
	lookup func() (*telego.File, error)
}

type attachmentKey struct{}

func withTelegramAttachment(ctx context.Context, bot *telego.Bot, id string) context.Context {
	lookup := sync.OnceValues(func() (*telego.File, error) { return bot.GetFile(&telego.GetFileParams{FileID: id}) })
	return context.WithValue(ctx, attachmentKey{}, telegramAttachment{id, lookup})
}

func lookupTelegramFile(ctx context.Context, bot *telego.Bot, id string) (*telego.File, error) {
	var file *telego.File
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if shared, ok := ctx.Value(attachmentKey{}).(telegramAttachment); ok && shared.id == id && attempt == 0 {
			file, err = shared.lookup()
		} else {
			file, err = bot.GetFile(&telego.GetFileParams{FileID: id})
		}
		if err == nil && file != nil && file.FilePath != "" {
			return file, nil
		}
		var apiErr *ta.Error
		if errors.As(err, &apiErr) && apiErr.ErrorCode < 500 {
			break
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	return nil, errors.New("getFile unavailable")
}
