package openiris

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/jpeg"
	"io"
	"log"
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
	type peer struct{ userID, chatID int64 }
	loaded := make(map[peer]image.Image)
	for _, source := range sources {
		author := source.Author
		if author.UserID == 0 && author.ChatID == 0 {
			continue
		}
		key := peer{author.UserID, author.ChatID}
		if photo, ok := loaded[key]; ok {
			out[author] = photo
			continue
		}
		photo, status := resolveQuoteAvatar(bot, author)
		out[author], loaded[key] = photo, photo
		if photo == nil {
			// Never log raw HTTP/Bot API errors: they may include a bot token.
			log.Printf("quote avatar: user_id=%d chat_id=%d fallback=initials status=%s", author.UserID, author.ChatID, status)
		}
	}
	return out
}

func resolveQuoteAvatar(bot *telego.Bot, author quoteAuthor) (image.Image, string) {
	tried := make(map[string]bool)
	try := func(fileID string) image.Image {
		if fileID == "" || tried[fileID] {
			return nil
		}
		tried[fileID] = true
		photo, _ := downloadQuoteAvatar(bot, fileID)
		return photo
	}
	profileStatus := ""
	if author.UserID != 0 {
		profileStatus = "profile_empty;"
		photos, err := bot.GetUserProfilePhotos(&telego.GetUserProfilePhotosParams{UserID: author.UserID, Limit: 1})
		if err != nil {
			profileStatus = "profile_lookup_failed;"
		}
		if err == nil && photos != nil && len(photos.Photos) > 0 {
			for _, size := range photos.Photos[0] {
				profileStatus = "profile_download_failed;"
				if photo := try(size.FileID); photo != nil {
					return photo, ""
				}
			}
		}
	}
	// A user can expose a public/fallback profile photo through getChat even
	// when getUserProfilePhotos is empty. Query only the known numeric peer;
	// hidden/anonymous authors never reach this function through the loader.
	id := author.UserID
	if id == 0 {
		id = author.ChatID
	}
	chat, err := bot.GetChat(&telego.GetChatParams{ChatID: tu.ID(id)})
	if err != nil {
		return nil, profileStatus + "chat_lookup_failed"
	}
	if chat == nil || chat.Photo == nil {
		return nil, profileStatus + "chat_photo_empty"
	}
	for _, fileID := range []string{chat.Photo.SmallFileID, chat.Photo.BigFileID} {
		if photo := try(fileID); photo != nil {
			return photo, ""
		}
	}
	return nil, profileStatus + "chat_photo_download_failed"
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
