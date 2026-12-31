package openiris

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mymmrac/telego"
	"golang.org/x/image/draw"
)

type chatJob struct {
	kind, text, fileID string
	fallbackID         string
}

func chatAttachment(msg *telego.Message) bool {
	if len(msg.Photo) > 0 {
		return true
	}
	if msg.Document == nil {
		return false
	}
	switch msg.Document.MimeType {
	case "image/jpeg", "image/png", "image/webp":
		return true
	}
	return strings.EqualFold(filepath.Ext(msg.Document.FileName), ".py")
}

var (
	chatPythonPrefix = regexp.MustCompile(`(?i)^(?:(?:запусти|выполни)\s+)?(?:python3?|питон|пайтон|py)(?:[\s:]+|$)`)
	chatSearchPrefix = regexp.MustCompile(`(?i)^(?:поиск|гугл|загугли|найди|поищи|search|web)(?:\s+в\s+(?:интернете|сети|гугле))?(?:[\s:]+|$)`)
	chatOCRPrefix    = regexp.MustCompile(`(?i)^(?:ocr|прочти|прочитай|распознай|перепиши|извлеки текст|что (?:тут |здесь |там )?написано)(?:[\s:?!.,]+|$)`)
)

// Explicit commands and attachments bypass the text planner entirely.
func parseChatJob(msg *telego.Message, prompt string) chatJob {
	job := chatJob{kind: "chat", text: prompt}
	entities := msg.Entities
	if msg.Text == "" {
		entities = msg.CaptionEntities
	}
	for _, e := range entities {
		if e.Type == telego.EntityTypeBlockquote || e.Type == "expandable_blockquote" {
			job.kind = "plain"
			return job
		}
	}
	if chatAttachment(msg) && !noTools.MatchString(prompt) {
		if len(msg.Photo) == 0 && strings.EqualFold(filepath.Ext(msg.Document.FileName), ".py") {
			if chatPythonPrefix.MatchString(prompt) || strings.EqualFold(prompt, "запусти") || strings.EqualFold(prompt, "выполни") {
				job.kind, job.fileID = "python", msg.Document.FileID
			} else {
				job.kind = "python-help"
			}
			return job
		}
		job.fileID, _, _ = extractTGFileMeta(msg)
		// Telegram usually has several independently downloadable sizes. A
		// medium preview is enough for vision; prefer full resolution for OCR.
		for i := len(msg.Photo) - 2; i >= 0; i-- {
			p := msg.Photo[i]
			if p.FileID != "" && p.FileID != job.fileID && p.FileSize <= 5<<20 && max(p.Width, p.Height) >= 300 {
				job.fallbackID = p.FileID
				break
			}
		}
		job.kind = "vision"
		if chatOCRPrefix.MatchString(prompt) {
			job.kind = "ocr"
		} else if job.fallbackID != "" {
			job.fileID, job.fallbackID = job.fallbackID, job.fileID
		}
		if prompt == "" {
			job.text = "Что на картинке?"
		}
		return job
	}
	return textChatJob(prompt)
}

func textChatJob(prompt string) chatJob {
	job := chatJob{kind: "chat", text: prompt}
	if noTools.MatchString(prompt) {
		job.kind = "plain"
		return job
	}
	if prefix := chatPythonPrefix.FindString(prompt); prefix != "" {
		job.kind, job.text = "python", strings.TrimSpace(prompt[len(prefix):])
		if strings.HasPrefix(job.text, "```") && strings.HasSuffix(job.text, "```") && len(job.text) >= 6 {
			job.text = strings.TrimSpace(strings.TrimPrefix(job.text[3:len(job.text)-3], "python\n"))
		}
	} else if prefix := chatSearchPrefix.FindString(prompt); prefix != "" {
		job.kind, job.text = "search", strings.TrimSpace(prompt[len(prefix):])
	}
	return job
}

func (c *mentionChat) runJob(ctx context.Context, bot *telego.Bot, job chatJob) (chatResult, error) {
	switch job.kind {
	case "plain":
		answer, err := c.generate(ctx, plainPrompt, job.text, nil)
		return plainChat(answer), err
	case "chat":
		if playfulCue.MatchString(job.text) && !seriousCue.MatchString(job.text) {
			answer, err := c.generate(ctx, banterPrompt, job.text, nil)
			return plainChat(answer), err
		}
		return c.plan(ctx, job.text)
	case "search":
		hits, problem := c.lookup(ctx, job.text)
		return c.searchResult(ctx, "", hits, problem), nil
	case "python-help":
		return chatNotice("Чтобы выполнить файл .py, напиши в подписи: @имя_бота запусти."), nil
	case "python":
		if job.fileID != "" {
			data, err := c.download(ctx, bot, job.fileID, 16<<10)
			if err != nil && !errors.Is(err, errTelegramFileSize) {
				return chatNotice("Telegram не отдал файл. Пришли его ещё раз."), nil
			}
			if err != nil || !utf8.Valid(data) {
				return chatNotice("Нужен файл .py в UTF-8 до 16 КиБ."), nil
			}
			job.text = string(data)
		}
		if job.text == "" {
			return chatNotice("Пример: py print(sum(range(10)))"), nil
		}
		return c.pythonResult(ctx, job.text), nil
	case "vision", "ocr":
		data, err := c.download(ctx, bot, job.fileID, 5<<20)
		if err != nil && job.fallbackID != "" && ctx.Err() == nil {
			data, err = c.download(ctx, bot, job.fallbackID, 5<<20)
		}
		if errors.Is(err, errTelegramFileSize) {
			return chatNotice("Картинка больше 5 МиБ. Пришли её как сжатое фото."), nil
		}
		if err != nil {
			log.Print("AI: image download failed after Telegram lookup")
			return chatNotice("Telegram не отдал картинку. Попробуй отправить её ещё раз как фото."), nil
		}
		side := 384
		if job.kind == "ocr" {
			side = 1800
		}
		photo, err := prepareChatPhoto(data, side)
		if err != nil {
			return chatNotice("Нужна картинка JPEG, PNG или WebP до 12 мегапикселей."), nil
		}
		if job.kind == "ocr" {
			return ocrResult(ctx, photo), nil
		}
		answer, err := c.vision(ctx, job.text, photo)
		if err != nil && ctx.Err() == nil {
			log.Print("AI: vision inference failed")
			return chatNotice("Картинку получила, но не смогла разобрать. Если нужен текст, пришли её с подписью «@имя_бота прочитай текст»."), nil
		}
		return plainChat(answer), err
	default:
		return chatResult{}, errors.New("unknown chat job")
	}
}

func (c *mentionChat) pythonResult(ctx context.Context, script string) chatResult {
	if containsCredential(script) {
		return chatNotice(privateChatNotice)
	}
	result := c.python(ctx, script)
	return chatResult{text: result, quote: script, notice: strings.HasPrefix(result, "Python: выполнение остановлено")}
}

func (c *mentionChat) download(ctx context.Context, bot *telego.Bot, id string, limit int64) ([]byte, error) {
	file, err := lookupTelegramFile(ctx, bot, id)
	if err != nil {
		return nil, err
	}
	if file.FileSize > limit {
		return nil, errTelegramFileSize
	}
	var r io.ReadCloser
	if filepath.IsAbs(file.FilePath) {
		// Telegram Bot API in local mode supplies an absolute file path.
		f, err := os.Open(file.FilePath)
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("invalid local file")
		}
		if info.Size() > limit {
			f.Close()
			return nil, errTelegramFileSize
		}
		r = f
	} else {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, bot.FileDownloadURL(file.FilePath), nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, errors.New("download failed")
		}
		r = resp.Body
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTelegramFileSize
	}
	return data, nil
}

func prepareChatPhoto(data []byte, side int) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	w, h := cfg.Width, cfg.Height
	if err != nil || (format != "jpeg" && format != "png" && format != "webp") || w < 1 || h < 1 || w > 8192 || h > 8192 || w*h > 12000000 {
		return nil, errors.New("invalid image")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if longest := max(w, h); longest > side {
		w, h = max(1, w*side/longest), max(1, h*side/longest)
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src)
	draw.ApproxBiLinear.Scale(out, out.Bounds(), img, img.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, out, &jpeg.Options{Quality: 92})
	return buf.Bytes(), err
}

// Bound both captured output and lifetime. No shell, inherited secrets or
// user-controlled executable, path or command-line options.
type chatOutput struct {
	buf    bytes.Buffer
	cancel context.CancelFunc
	full   bool
}

func (out *chatOutput) Write(p []byte) (int, error) {
	if n := 8192 - out.buf.Len(); len(p) > n {
		out.buf.Write(p[:n])
		out.full = true
		out.cancel()
		return len(p), nil
	}
	return out.buf.Write(p)
}

func chatProcess(ctx context.Context, timeout time.Duration, input []byte, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/nice", append([]string{"-n", "15"}, args...)...)
	cmd.Env = []string{"OMP_THREAD_LIMIT=1", "LANG=C.UTF-8"}
	cmd.Dir = "/"
	cmd.Stdin = bytes.NewReader(input)
	out := &chatOutput{cancel: cancel}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	text := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(out.buf.String(), "")))
	if out.full {
		return text + "\n… Вывод сокращён.", nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return text, err
}

func readChatText(ctx context.Context, image []byte) string {
	return ocrResult(ctx, image).text
}

func ocrResult(ctx context.Context, image []byte) chatResult {
	text, err := chatProcess(ctx, 8*time.Second, image, "/usr/bin/tesseract", "stdin", "stdout", "-l", "rus+eng")
	if err != nil {
		return chatNotice("Сейчас не могу распознать текст.")
	}
	if text == "" {
		return chatNotice("Не разобрала текст. Попробуй прислать крупнее.")
	}
	return plainChat(text)
}

func runChatPython(ctx context.Context, script string) string {
	// The only guest directory is a root-owned, read-only Python stdlib.
	// Only the locally precompiled interpreter is trusted. Code goes to stdin.
	const base = "/usr/local/lib/openiris-python"
	const runner = `import sys
try:
    exec(compile(sys.stdin.buffer.read(), '<chat>', 'exec'), {'__name__': '__main__'})
except Exception as exc:
    print(type(exc).__name__ + ':', exc)`
	text, err := chatProcess(ctx, 3*time.Second, []byte(script), "/usr/bin/wasmtime", "run", "--allow-precompiled",
		"-W", "fuel=5000000000,max-memory-size=67108864", "-S", "inherit-network=n,tcp=n,udp=n,allow-ip-name-lookup=n,inherit-env=n,max-resources=128",
		"--dir", base+"/lib::/usr/local/lib", "--argv0", "/usr/local/bin/python", base+"/python.cwasm", "-I", "-B", "-S", "-u", "-c", runner)
	if err != nil {
		return "Python: выполнение остановлено. Проверь код и лимиты песочницы (3 с, 64 МиБ)."
	}
	if text == "" {
		return "Python: выполнено без вывода."
	}
	return "Python:\n" + text
}
