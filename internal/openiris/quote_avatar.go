package openiris

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/mymmrac/telego"
	tu "github.com/mymmrac/telego/telegoutil"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// Avatars are request-local: no profile image survives a privacy change and
// no unbounded image cache or Telegram download URL is stored in history.
func loadQuoteAvatars(bot *telego.Bot, sources []quoteSource) map[quoteAuthor]image.Image {
	out := make(map[quoteAuthor]image.Image)
	for _, source := range sources {
		author := source.Author
		if author.UserID == 0 && author.ChatID == 0 {
			continue
		}
		if _, loaded := out[author]; loaded {
			continue
		}
		out[author] = nil
		fileID := ""
		if author.UserID != 0 {
			photos, err := bot.GetUserProfilePhotos(&telego.GetUserProfilePhotosParams{UserID: author.UserID, Limit: 1})
			if err == nil && photos != nil && len(photos.Photos) > 0 && len(photos.Photos[0]) > 0 {
				fileID = photos.Photos[0][0].FileID
			}
		} else {
			chat, err := bot.GetChat(&telego.GetChatParams{ChatID: tu.ID(author.ChatID)})
			if err == nil && chat != nil && chat.Photo != nil {
				fileID = chat.Photo.SmallFileID
			}
		}
		if fileID == "" {
			continue
		}
		photo, err := downloadQuoteAvatar(bot, fileID)
		if err == nil {
			out[author] = photo
		}
	}
	return out
}

func downloadQuoteAvatar(bot *telego.Bot, fileID string) (image.Image, error) {
	file, err := bot.GetFile(&telego.GetFileParams{FileID: fileID})
	if err != nil {
		return nil, err
	}
	if file == nil || file.FilePath == "" {
		return nil, errors.New("нет файла аватара")
	}
	const maxBytes = 4 << 20
	if file.FileSize > maxBytes {
		return nil, errors.New("слишком большой аватар")
	}
	var reader io.ReadCloser
	if filepath.IsAbs(file.FilePath) {
		reader, err = os.Open(file.FilePath)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, bot.FileDownloadURL(file.FilePath), nil)
		if reqErr != nil {
			return nil, reqErr
		}
		// Do not send the bot-token-bearing URL through redirects to another host.
		client := &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
		resp, getErr := client.Do(req)
		if getErr != nil {
			return nil, getErr
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, errors.New("аватар недоступен")
		}
		reader = resp.Body
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, errors.New("слишком большой аватар")
	}
	return decodeQuoteAvatar(data)
}

func decodeQuoteAvatar(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 4096 || cfg.Height > 4096 || int64(cfg.Width)*int64(cfg.Height) > 4*1024*1024 {
		return nil, errors.New("недопустимый размер аватара")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	// Crop before resizing; never stretch a non-square profile photo.
	b := img.Bounds()
	side := min(b.Dx(), b.Dy())
	x, y := b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2
	out := image.NewNRGBA(image.Rect(0, 0, 150, 150))
	draw.CatmullRom.Scale(out, out.Bounds(), img, image.Rect(x, y, x+side, y+side), draw.Src, nil)
	return out, nil
}
