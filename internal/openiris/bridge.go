package openiris

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mymmrac/telego"
)

type bridgeConfig struct {
	Enabled        bool
	AllowedThreads string
}

var (
	globalTGBot   *telego.Bot
	bridgeURLRe   = regexp.MustCompile(`https?://\S+`)
	bridgeFileExt = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true,
		".bmp": true, ".tif": true, ".tiff": true, ".heic": true, ".avif": true, ".svg": true,
		".mp4": true, ".mov": true, ".webm": true, ".mkv": true, ".avi": true,
		".mp3": true, ".m4a": true, ".flac": true, ".wav": true, ".aac": true, ".ogg": true, ".opus": true,
		".pdf": true, ".zip": true, ".7z": true, ".rar": true, ".tar": true, ".gz": true, ".xz": true,
		".txt": true, ".md": true, ".csv": true, ".json": true, ".xml": true, ".log": true,
		".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
		".apk": true, ".deb": true, ".rpm": true,
	}
)

func bridgeSettings() bridgeConfig {
	appCfgMu.RLock()
	defer appCfgMu.RUnlock()
	return appCfg.Bridge
}

func isBridgeThreadAllowed(hasThread bool, threadID int) bool {
	spec := strings.TrimSpace(bridgeSettings().AllowedThreads)
	if spec == "" {
		return true
	}
	for _, raw := range strings.Split(spec, ",") {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" {
			continue
		}
		if tok == "all" || tok == "*" {
			return true
		}
		if !hasThread && (tok == "general" || tok == "null" || tok == "0") {
			return true
		}
		if hasThread {
			if id, err := strconv.Atoi(tok); err == nil && id == threadID {
				return true
			}
		}
	}
	return false
}

func bridgeForwardTGToXMPP(ctx context.Context, bot *telego.Bot, msg *telego.Message) {
	if !bridgeSettings().Enabled || globalXMPPClient == nil || msg == nil || msg.From == nil || msg.From.IsBot {
		return
	}
	if !configuredGroup(msg.Chat) || telegramSensitive(msg) || secretRequest.MatchString(chatText(msg)) {
		return
	}
	if meUser != nil {
		if _, addressed := mentionPrompt(chatText(msg), meUser.Username); addressed {
			return
		}
	}

	hasThread := msg.IsTopicMessage && msg.MessageThreadID != 0
	if !isBridgeThreadAllowed(hasThread, msg.MessageThreadID) {
		return
	}

	displayName := buildDisplayName(msg.From.FirstName, msg.From.LastName, msg.From.Username)
	if displayName == "" {
		displayName = "Telegram"
	}

	prefix := ""
	if hasThread {
		topicName := ""
		if msg.ReplyToMessage != nil && msg.ReplyToMessage.ForumTopicCreated != nil {
			topicName = strings.TrimSpace(msg.ReplyToMessage.ForumTopicCreated.Name)
		}
		if topicName != "" {
			prefix = "#" + topicName + " "
		} else {
			prefix = fmt.Sprintf("#topic_%d ", msg.MessageThreadID)
		}
	}

	body := strings.TrimSpace(msg.Text)
	if body == "" {
		body = strings.TrimSpace(msg.Caption)
	}

	replyPrefix := ""
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.From != nil && !msg.ReplyToMessage.From.IsBot && msg.ReplyToMessage.ForumTopicCreated == nil {
		rName := buildDisplayName(msg.ReplyToMessage.From.FirstName, msg.ReplyToMessage.From.LastName, msg.ReplyToMessage.From.Username)
		rText := strings.TrimSpace(msg.ReplyToMessage.Text)
		if rText == "" {
			rText = strings.TrimSpace(msg.ReplyToMessage.Caption)
		}
		if rText != "" {
			runes := []rune(rText)
			if len(runes) > 60 {
				rText = string(runes[:60]) + "…"
			}
			replyPrefix = fmt.Sprintf("> %s: %s\n", rName, rText)
		}
	}

	fullBody := replyPrefix + body
	if containsCredential(displayName, prefix, fullBody) {
		return
	}

	fileID, filename, contentType := extractTGFileMeta(msg)
	if fileID != "" {
		data, err := downloadTGFileBytes(ctx, bot, fileID)
		if err == nil && len(data) > 0 {
			if sensitiveFile(data) {
				return
			}
			if url, err := globalXMPPClient.UploadFile(filename, contentType, data); err == nil && url != "" {
				if containsCredential(url) {
					return
				}
				header := fmt.Sprintf("%s%s:", prefix, displayName)
				if fullBody != "" {
					header = fmt.Sprintf("%s%s: %s", prefix, displayName, fullBody)
				}
				_ = globalXMPPClient.SendRoom(header)
				_ = globalXMPPClient.SendRoomOOB(url)
				return
			} else if err != nil {
				log.Print("bridge: xmpp upload failed")
			}
		} else if err != nil {
			log.Print("bridge: tg download failed")
		}
		if fullBody != "" {
			_ = globalXMPPClient.SendRoom(fmt.Sprintf("%s%s: [file: %s] %s", prefix, displayName, filename, fullBody))
		} else {
			_ = globalXMPPClient.SendRoom(fmt.Sprintf("%s%s: [file: %s]", prefix, displayName, filename))
		}
		return
	}

	if fullBody == "" {
		return
	}
	_ = globalXMPPClient.SendRoom(fmt.Sprintf("%s%s: %s", prefix, displayName, fullBody))
}

func extractTGFileMeta(msg *telego.Message) (fileID, filename, contentType string) {
	switch {
	case len(msg.Photo) > 0:
		best := msg.Photo[len(msg.Photo)-1]
		return best.FileID, fmt.Sprintf("tg_%s.jpg", best.FileUniqueID), "image/jpeg"
	case msg.Document != nil:
		name := msg.Document.FileName
		if name == "" {
			name = "file_" + msg.Document.FileUniqueID
		}
		mime := msg.Document.MimeType
		if mime == "" {
			mime = "application/octet-stream"
		}
		return msg.Document.FileID, name, mime
	case msg.Video != nil:
		name := msg.Video.FileName
		if name == "" {
			name = "video_" + msg.Video.FileUniqueID + ".mp4"
		}
		mime := msg.Video.MimeType
		if mime == "" {
			mime = "video/mp4"
		}
		return msg.Video.FileID, name, mime
	case msg.VideoNote != nil:
		return msg.VideoNote.FileID, "round_" + msg.VideoNote.FileUniqueID + ".mp4", "video/mp4"
	case msg.Voice != nil:
		mime := msg.Voice.MimeType
		if mime == "" {
			mime = "audio/ogg"
		}
		return msg.Voice.FileID, "voice_" + msg.Voice.FileUniqueID + ".ogg", mime
	case msg.Audio != nil:
		name := msg.Audio.FileName
		if name == "" {
			name = "audio_" + msg.Audio.FileUniqueID + ".mp3"
		}
		mime := msg.Audio.MimeType
		if mime == "" {
			mime = "audio/mpeg"
		}
		return msg.Audio.FileID, name, mime
	case msg.Animation != nil:
		name := msg.Animation.FileName
		if name == "" {
			name = "anim_" + msg.Animation.FileUniqueID + ".mp4"
		}
		mime := msg.Animation.MimeType
		if mime == "" {
			mime = "video/mp4"
		}
		return msg.Animation.FileID, name, mime
	case msg.Sticker != nil:
		if msg.Sticker.IsVideo {
			return msg.Sticker.FileID, "sticker.webm", "video/webm"
		}
		if msg.Sticker.IsAnimated {
			return msg.Sticker.FileID, "sticker.tgs", "application/x-tgsticker"
		}
		return msg.Sticker.FileID, "sticker.webp", "image/webp"
	}
	return "", "", ""
}

func downloadTGFileBytes(ctx context.Context, bot *telego.Bot, fileID string) ([]byte, error) {
	file, err := lookupTelegramFile(ctx, bot, fileID)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(file.FilePath, "/") {
		return os.ReadFile(file.FilePath)
	}
	dlURL := bot.FileDownloadURL(file.FilePath)
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(dlURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 50*1024*1024))
}

func bridgeForwardXMPPToTG(msg xmppIncoming) {
	if !bridgeSettings().Enabled || globalTGBot == nil || configuredChatID() == 0 || msg.Encrypted || containsCredential(msg.Body, msg.Nick, msg.OOBURL) || secretRequest.MatchString(msg.Body) {
		return
	}

	fileURL := strings.TrimSpace(msg.OOBURL)
	if fileURL == "" {
		for _, match := range bridgeURLRe.FindAllString(msg.Body, -1) {
			candidate := strings.TrimRight(match, ").,;\"'")
			clean := candidate
			if q := strings.IndexByte(clean, '?'); q >= 0 {
				clean = clean[:q]
			}
			ext := strings.ToLower(path.Ext(clean))
			if bridgeFileExt[ext] {
				fileURL = candidate
				break
			}
		}
	}

	if fileURL != "" && (strings.HasPrefix(fileURL, "http://") || strings.HasPrefix(fileURL, "https://")) {
		if bridgeSendURLFileToTG(msg.Nick, strings.TrimSpace(strings.ReplaceAll(msg.Body, fileURL, "")), fileURL) {
			return
		}
	}

	text := strings.TrimSpace(msg.Body)
	if text == "" {
		text = fileURL
	}
	if text == "" {
		return
	}
	formatted := fmt.Sprintf("<b>%s</b>: %s", html.EscapeString(msg.Nick), html.EscapeString(text))
	_, err := globalTGBot.SendMessage(&telego.SendMessageParams{
		ChatID:    telego.ChatID{ID: configuredChatID()},
		Text:      formatted,
		ParseMode: telego.ModeHTML,
		LinkPreviewOptions: &telego.LinkPreviewOptions{
			IsDisabled: true,
		},
	})
	if err != nil {
		log.Print("bridge: xmpp->tg send failed")
	}
}

func bridgeSendURLFileToTG(nick, captionBody, fileURL string) bool {
	client := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(fileURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return false
	}
	defer resp.Body.Close()

	ctype := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if ctype == "text/html" || ctype == "application/xhtml+xml" {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 50*1024*1024))
	if sensitiveFile(data) {
		return true
	} // Do not fall back to posting its URL.
	if err != nil || len(data) == 0 {
		return false
	}

	cleanURL := fileURL
	if q := strings.IndexByte(cleanURL, '?'); q >= 0 {
		cleanURL = cleanURL[:q]
	}
	name := path.Base(cleanURL)
	if name == "" || name == "." || name == "/" {
		name = "file.bin"
	}

	caption := fmt.Sprintf("<b>%s</b>:", html.EscapeString(nick))
	if captionBody != "" {
		caption = fmt.Sprintf("<b>%s</b>: %s", html.EscapeString(nick), html.EscapeString(captionBody))
	}
	if len(caption) > 1024 {
		caption = ""
	}

	_, err = globalTGBot.SendDocument(&telego.SendDocumentParams{
		ChatID:    telego.ChatID{ID: configuredChatID()},
		Document:  telego.InputFile{File: namedReader{Reader: bytes.NewReader(data), name: name}},
		Caption:   caption,
		ParseMode: telego.ModeHTML,
	})
	if err != nil {
		log.Print("bridge: xmpp->tg sendDocument failed")
		return false
	}
	return true
}

func handleBridgeUtilityCommand(bot *telego.Bot, msg *telego.Message) bool {
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		return false
	}
	reply := func(out string) {
		params := &telego.SendMessageParams{
			ChatID:    telego.ChatID{ID: msg.Chat.ID},
			Text:      out,
			ParseMode: telego.ModeHTML,
		}
		if msg.IsTopicMessage && msg.MessageThreadID != 0 {
			params.MessageThreadID = msg.MessageThreadID
		}
		_, _ = bot.SendMessage(params)
	}
	switch {
	case strings.HasPrefix(text, "/id") && (len(text) == 3 || text[3] == ' ' || text[3] == '@'):
		if msg.IsTopicMessage && msg.MessageThreadID != 0 {
			reply(fmt.Sprintf("Chat ID: <code>%d</code>\nTopic thread_id: <code>%d</code>", msg.Chat.ID, msg.MessageThreadID))
		} else {
			reply(fmt.Sprintf("Chat ID: <code>%d</code>\nTopic thread_id: <code>null</code> (#General)", msg.Chat.ID))
		}
		return true
	case strings.HasPrefix(text, "/versionnews") && (len(text) == 12 || text[12] == ' ' || text[12] == '@'):
		reply("opennet-news\nGPL v3.0\ncreator: @qvkap\nhttps://github.com/qvkap/opennet-news.git")
		return true
	case strings.HasPrefix(text, "/version") && (len(text) == 8 || text[8] == ' ' || text[8] == '@'):
		reply("openiris-ng\nGPL v3.0\ncreator: @qvkap\nforked from: kappucin/openiris\nhttps://github.com/qvkap/openiris-ng")
		return true
	}
	return false
}
