package openiris

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/HugoSmits86/nativewebp"
	"github.com/fogleman/gg"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/text/unicode/norm"
)

// Same type family as quote-api; keep the SIL OFL beside the embedded files.
//
//go:embed assets/quote-fonts/NotoSans-Regular.ttf
var quoteRegularTTF []byte

//go:embed assets/quote-fonts/NotoSans-Bold.ttf
var quoteBoldTTF []byte

var quoteFonts struct {
	sync.Once
	regular, bold *opentype.Font
	err           error
}

func quoteFontFaces(size float64) (font.Face, font.Face, error) {
	quoteFonts.Do(func() {
		quoteFonts.regular, quoteFonts.err = opentype.Parse(quoteRegularTTF)
		if quoteFonts.err == nil {
			quoteFonts.bold, quoteFonts.err = opentype.Parse(quoteBoldTTF)
		}
	})
	if quoteFonts.err != nil {
		return nil, nil, quoteFonts.err
	}
	options := &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull}
	regular, err := opentype.NewFace(quoteFonts.regular, options)
	if err != nil {
		return nil, nil, err
	}
	bold, err := opentype.NewFace(quoteFonts.bold, options)
	if err != nil {
		regular.Close()
		return nil, nil, err
	}
	return regular, bold, nil
}

func quoteTextWidth(face font.Face, text string) float64 {
	return float64(font.MeasureString(face, text)) / 64
}

func quoteEllipsis(face font.Face, text string, width float64) string {
	if quoteTextWidth(face, text) <= width {
		return text
	}
	runes := []rune(text)
	for len(runes) > 0 && quoteTextWidth(face, string(runes)+"…") > width {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + "…"
}

func quoteWrap(face font.Face, text string, width float64) []string {
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		line := ""
		for _, word := range strings.Fields(paragraph) {
			candidate := word
			if line != "" {
				candidate = line + " " + word
			}
			if quoteTextWidth(face, candidate) <= width {
				line = candidate
				continue
			}
			if line != "" {
				lines = append(lines, line)
				line = ""
			}
			// Split long URLs/words at rune boundaries, never bytes.
			for _, r := range word {
				candidate = line + string(r)
				if line != "" && quoteTextWidth(face, candidate) > width {
					lines = append(lines, line)
					line = string(r)
				} else {
					line = candidate
				}
			}
		}
		lines = append(lines, line)
	}
	return lines
}

type quoteRenderBlock struct {
	Author, Initial, ContextAuthor string
	Lines, ContextLines            []string
	Y, Width, Height               float64
	NameY, ContextY, TextY         float64
}

// Geometry follows quote-api's glass preset (styles.js/composer.js), in
// logical pixels. Measure first; only the final output is scaled to 512px.
const (
	quoteAvatarSize   = 50.0
	quoteBubbleX      = 60.0
	quoteInset        = 16.0
	quoteMaxTextWidth = 408.0
)

func quoteInitials(name string) string {
	var initials []rune
	for _, word := range strings.Fields(name) {
		for _, r := range word {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				initials = append(initials, unicode.ToUpper(r))
				break
			}
		}
	}
	if len(initials) > 2 {
		initials = []rune{initials[0], initials[len(initials)-1]}
	}
	if len(initials) == 0 {
		return "?"
	}
	return string(initials)
}

func quoteCap(face font.Face) float64 { return float64(face.Metrics().CapHeight) / 64 }

func quoteLinesHeight(face font.Face, lines []string, step float64) float64 {
	if len(lines) == 0 {
		return 0
	}
	ink, _ := font.BoundString(face, lines[len(lines)-1])
	return quoteCap(face) + float64(len(lines)-1)*step + math.Max(0, float64(ink.Max.Y)/64)
}

// Telegram permits emoji-only names, styled Unicode letters and invisible
// fillers. gg skips missing glyphs entirely, so a nonempty string can still
// draw a completely blank header. Prefer readable name glyphs, then the real
// @username supplied by Telegram, never an identity guessed from a name.
func quoteAuthorLabel(face font.Face, author quoteAuthor) string {
	visible := func(text string) string {
		var out strings.Builder
		for _, r := range norm.NFKC.String(text) {
			if unicode.IsSpace(r) {
				out.WriteByte(' ')
				continue
			}
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2800 || r == 0x115f || r == 0x1160 || r == 0x3164 || r == 0xffa0 {
				continue
			}
			bounds, _, ok := face.GlyphBounds(r)
			if ok && bounds.Min.X < bounds.Max.X && bounds.Min.Y < bounds.Max.Y {
				out.WriteRune(r)
			}
		}
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if name := visible(author.Name); name != "" {
		return name
	}
	if username := visible(strings.TrimPrefix(author.Username, "@")); username != "" {
		return "@" + username
	}
	return "Участник"
}

func quoteLayout(sources []quoteSource, options quoteOptions, regular, name, reply, replyBold font.Face, size float64) ([]quoteRenderBlock, float64, float64) {
	y, width := 4.0, 0.0
	var blocks []quoteRenderBlock
	for _, source := range sources {
		author := quoteAuthorLabel(name, source.Author)
		block := quoteRenderBlock{Author: quoteEllipsis(name, author, quoteMaxTextWidth), Initial: quoteInitials(author), Y: y}
		block.Lines = quoteWrap(regular, source.Text, quoteMaxTextWidth)
		contentWidth := quoteTextWidth(name, block.Author)
		cursor := quoteInset
		block.NameY = cursor + quoteCap(name)
		cursor += quoteLinesHeight(name, []string{block.Author}, size)
		if options.Context && source.Context.Text != "" {
			cursor += 12
			block.ContextAuthor = quoteEllipsis(replyBold, quoteAuthorLabel(replyBold, source.Context.Author), quoteMaxTextWidth-24)
			block.ContextLines = quoteWrap(reply, source.Context.Text, quoteMaxTextWidth-24)
			if len(block.ContextLines) > 2 {
				block.ContextLines = block.ContextLines[:2]
				block.ContextLines[1] = quoteEllipsis(reply, block.ContextLines[1]+"…", quoteMaxTextWidth-24)
			}
			block.ContextY = cursor
			contextWidth := quoteTextWidth(replyBold, block.ContextAuthor)
			for _, line := range block.ContextLines {
				contextWidth = math.Max(contextWidth, quoteTextWidth(reply, line))
			}
			contentWidth = math.Max(contentWidth, contextWidth+24)
			cursor += 8 + quoteLinesHeight(replyBold, []string{block.ContextAuthor}, size) + 8 + quoteLinesHeight(reply, block.ContextLines, size*19/24*1.2) + 8 + 12
		} else {
			cursor += 14
		}
		block.TextY = cursor + quoteCap(regular)
		for _, line := range block.Lines {
			contentWidth = math.Max(contentWidth, quoteTextWidth(regular, line))
		}
		block.Width = math.Max(100, math.Ceil(contentWidth)+2*quoteInset)
		block.Height = cursor + quoteLinesHeight(regular, block.Lines, size*1.2) + quoteInset
		blocks = append(blocks, block)
		width = math.Max(width, quoteBubbleX+block.Width+12)
		y += math.Max(block.Height, quoteAvatarSize+2) + 8
	}
	return blocks, width, y + 4
}

func quoteRGB(hex string) (color.NRGBA, error) {
	value, ok := parseQuoteColor(hex)
	if !ok {
		return color.NRGBA{}, errors.New("неверный цвет цитаты")
	}
	n, err := strconv.ParseUint(value[1:], 16, 24)
	return color.NRGBA{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n), A: 255}, err
}

func quotePeerIndex(author quoteAuthor) int {
	id := author.UserID
	if id == 0 {
		id = author.ChatID
	}
	if id < 0 {
		id = -id
		if id >= 1000000000000 {
			id -= 1000000000000
		}
	}
	if id == 0 {
		return 1
	}
	return int(id % 7)
}

func quoteNameColor(author quoteAuthor, light bool) color.NRGBA {
	dark := []string{"#ff8e86", "#ffa357", "#b18fff", "#4dd6bf", "#45e8d1", "#7ac9ff", "#ff7fd5"}
	bright := []string{"#fc5c51", "#fa790f", "#895dd5", "#0fb297", "#0fc9d6", "#3ca5ec", "#d54faf"}
	palette := dark
	if light {
		palette = bright
	}
	c, _ := quoteRGB(palette[quotePeerIndex(author)])
	return c
}

func quoteBubblePath(dc *gg.Context, x, y, w, h float64) {
	r := math.Min(25, math.Min(w, h)/2)
	dc.NewSubPath()
	dc.MoveTo(x+r, y)
	dc.LineTo(x+w-r, y)
	dc.CubicTo(x+w-r*0.448, y, x+w, y+r*0.448, x+w, y+r)
	dc.LineTo(x+w, y+h-r)
	dc.CubicTo(x+w, y+h-r*0.448, x+w-r*0.448, y+h, x+w-r, y+h)
	dc.LineTo(x-14, y+h)
	dc.CubicTo(x-14*0.4, y+h, x, y+h-r*0.3, x, y+h-r)
	dc.LineTo(x, y+r)
	dc.CubicTo(x, y+r*0.448, x+r*0.448, y, x+r, y)
	dc.ClosePath()
}

// Rasterize glyphs at the final output resolution instead of stretching a
// low-resolution text mask when a short quote expands to fill the sticker.
func quoteDrawString(dc *gg.Context, face font.Face, text string, x, y, scale float64) {
	dc.Push()
	dc.Scale(1/scale, 1/scale)
	dc.SetFontFace(face)
	dc.DrawString(text, x*scale, y*scale)
	dc.Pop()
}

func quoteDrawAvatar(dc *gg.Context, photo image.Image, initial string, author quoteAuthor, y, scale float64, face font.Face) {
	dc.Push()
	dc.DrawCircle(25, y+25, 25)
	dc.Clip()
	if photo != nil {
		b := photo.Bounds()
		k := quoteAvatarSize / float64(min(b.Dx(), b.Dy()))
		dc.Translate(25-float64(b.Dx())*k/2, y+25-float64(b.Dy())*k/2)
		dc.Scale(k, k)
		dc.DrawImage(photo, -b.Min.X, -b.Min.Y)
	} else {
		pairs := [][2]string{{"#ff885e", "#ff516a"}, {"#ffcd6a", "#ffa85c"}, {"#e0a2f3", "#d669ed"}, {"#a0de7e", "#54cb68"}, {"#53edd6", "#28c9b7"}, {"#72d5fd", "#2a9ef1"}, {"#ffa8a8", "#ff719a"}}
		pair := pairs[quotePeerIndex(author)]
		a, _ := quoteRGB(pair[0])
		b, _ := quoteRGB(pair[1])
		gradient := gg.NewLinearGradient(0, y, 0, y+50)
		gradient.AddColorStop(0, a)
		gradient.AddColorStop(1, b)
		dc.SetFillStyle(gradient)
		dc.DrawRectangle(0, y, 50, 50)
		dc.Fill()
		dc.SetRGB(1, 1, 1)
		quoteDrawString(dc, face, initial, 25-quoteTextWidth(face, initial)/scale/2, y+25+quoteCap(face)/scale/2, scale)
	}
	dc.Pop()
	// gg's Pop intentionally retains the current clip mask.
	dc.ResetClip()
}

func renderQuote(sources []quoteSource, options quoteOptions) ([]byte, error) {
	return renderQuoteWithAvatars(sources, options, nil)
}

func renderQuoteWithAvatars(sources []quoteSource, options quoteOptions, avatars map[quoteAuthor]image.Image) ([]byte, error) {
	if len(sources) == 0 || len(sources) > 10 {
		return nil, errors.New("для цитаты нужно 1…10 сообщений")
	}
	if options.Format != "webp" && options.Format != "p" && options.Format != "i" {
		return nil, errors.New("неизвестный формат цитаты")
	}
	total := 0
	for _, source := range sources {
		if source.Unavailable || source.Text == "" {
			return nil, errors.New("сообщение нельзя цитировать")
		}
		total += utf16Len(source.Text)
	}
	if total > 4096 {
		return nil, errors.New("слишком много текста: максимум 4096 UTF-16 единиц; выберите меньше сообщений")
	}
	if options.Color == "" {
		options.Color = "#202c33"
	}
	background, err := quoteRGB(options.Color)
	if err != nil {
		return nil, err
	}
	light := (int(background.R)*299 + int(background.G)*587 + int(background.B)*114) > 150000
	foreground := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	if light {
		foreground = color.NRGBA{A: 255}
	}
	maxHeight := 512.0
	scale := 1.0
	if options.Format != "webp" {
		maxHeight = 1200
		scale = 1.5
	}
	var regular, bold, name, small, smallBold font.Face
	var blocks []quoteRenderBlock
	var width, height, size float64
	closeFaces := func() {
		for _, face := range []font.Face{regular, bold, name, small, smallBold} {
			if face != nil {
				face.Close()
			}
		}
		regular, bold, name, small, smallBold = nil, nil, nil, nil, nil
	}
	defer closeFaces()
	for size = 24; size >= 14; size -= 2 {
		regular, bold, err = quoteFontFaces(size)
		if err != nil {
			return nil, fmt.Errorf("шрифт цитаты: %w", err)
		}
		var unused font.Face
		unused, name, err = quoteFontFaces(size * 20 / 24)
		if unused != nil {
			unused.Close()
		}
		if err != nil {
			return nil, fmt.Errorf("шрифт имени: %w", err)
		}
		small, smallBold, err = quoteFontFaces(size * 19 / 24)
		if err != nil {
			return nil, fmt.Errorf("шрифт контекста: %w", err)
		}
		blocks, width, height = quoteLayout(sources, options, regular, name, small, smallBold, size)
		if height <= maxHeight {
			break
		}
		closeFaces()
	}
	if regular == nil {
		return nil, errors.New("текст не помещается; выберите меньше сообщений или PNG: /q p")
	}
	if options.Format == "webp" {
		scale = 512 / math.Max(width, height)
	}
	// The layout is in logical pixels; rendering faces use device pixels.
	closeFaces()
	regular, bold, err = quoteFontFaces(size * scale)
	if err != nil {
		return nil, fmt.Errorf("шрифт цитаты: %w", err)
	}
	var unused font.Face
	unused, name, err = quoteFontFaces(size * 20 / 24 * scale)
	if unused != nil {
		unused.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("шрифт имени: %w", err)
	}
	small, smallBold, err = quoteFontFaces(size * 19 / 24 * scale)
	if err != nil {
		return nil, fmt.Errorf("шрифт контекста: %w", err)
	}
	dc := gg.NewContext(int(math.Round(width*scale)), int(math.Round(height*scale)))
	dc.Scale(scale, scale)
	for i, block := range blocks {
		source := sources[i]
		accent := quoteNameColor(source.Author, light)
		dc.SetColor(background)
		if !light {
			fill := gg.NewLinearGradient(0, block.Y, 0, block.Y+block.Height*0.6)
			top := background
			top.R += uint8(float64(255-top.R) * 0.05)
			top.G += uint8(float64(255-top.G) * 0.05)
			top.B += uint8(float64(255-top.B) * 0.05)
			fill.AddColorStop(0, top)
			fill.AddColorStop(1, background)
			dc.SetFillStyle(fill)
		}
		quoteBubblePath(dc, quoteBubbleX, block.Y, block.Width, block.Height)
		dc.Fill()
		// Subtle glass edge, clipped inside the bubble, with a top highlight.
		dc.Push()
		quoteBubblePath(dc, quoteBubbleX, block.Y, block.Width, block.Height)
		dc.Clip()
		rim := gg.NewLinearGradient(0, block.Y, 0, block.Y+30)
		if light {
			rim.AddColorStop(0, color.NRGBA{A: 18})
			rim.AddColorStop(1, color.NRGBA{A: 18})
		} else {
			rim.AddColorStop(0, color.NRGBA{255, 255, 255, 110})
			rim.AddColorStop(1, color.NRGBA{255, 255, 255, 15})
		}
		dc.SetStrokeStyle(rim)
		dc.SetLineWidth(2)
		quoteBubblePath(dc, quoteBubbleX, block.Y, block.Width, block.Height)
		dc.Stroke()
		dc.Pop()
		dc.ResetClip()
		quoteDrawAvatar(dc, avatars[source.Author], block.Initial, source.Author, block.Y+math.Max(block.Height, 52)-52, scale, name)
		dc.SetColor(accent)
		quoteDrawString(dc, name, block.Author, quoteBubbleX+quoteInset, block.Y+block.NameY, scale)
		if len(block.ContextLines) > 0 {
			x, y := quoteBubbleX+quoteInset, block.Y+block.ContextY
			h := 16 + quoteLinesHeight(smallBold, []string{block.ContextAuthor}, size)/scale + 8 + quoteLinesHeight(small, block.ContextLines, size*19/24*1.2*scale)/scale
			replyAccent := quoteNameColor(source.Context.Author, light)
			tint := replyAccent
			tint.A = 26
			dc.SetColor(tint)
			dc.DrawRoundedRectangle(x, y, block.Width-2*quoteInset, h, 9)
			dc.Fill()
			dc.SetColor(replyAccent)
			dc.DrawRoundedRectangle(x, y, 4, h, 2)
			dc.Fill()
			y += 8 + quoteCap(smallBold)/scale
			quoteDrawString(dc, smallBold, block.ContextAuthor, x+12, y, scale)
			y += (quoteLinesHeight(smallBold, []string{block.ContextAuthor}, size)-quoteCap(smallBold)+quoteCap(small))/scale + 8
			secondary := foreground
			secondary.A = 200
			dc.SetColor(secondary)
			for _, line := range block.ContextLines {
				quoteDrawString(dc, small, line, x+12, y, scale)
				y += size * 19 / 24 * 1.2
			}
		}
		dc.SetColor(foreground)
		y := block.Y + block.TextY
		for _, line := range block.Lines {
			quoteDrawString(dc, regular, line, quoteBubbleX+quoteInset, y, scale)
			y += size * 1.2
		}
	}
	var data bytes.Buffer
	if options.Format == "webp" {
		err = nativewebp.Encode(&data, dc.Image(), nil)
		if data.Len() > 512*1024 {
			return nil, errors.New("стикер превышает 512 КБ; используйте /q i")
		}
	} else {
		err = png.Encode(&data, dc.Image())
	}
	if err != nil {
		return nil, fmt.Errorf("кодирование цитаты: %w", err)
	}
	return data.Bytes(), nil
}
