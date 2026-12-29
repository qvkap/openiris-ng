package openiris

import (
	"bytes"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/HugoSmits86/nativewebp"
	"github.com/fogleman/gg"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
)

var quoteFonts struct {
	sync.Once
	regular, bold *opentype.Font
	err           error
}

func quoteFontFaces(size float64) (font.Face, font.Face, error) {
	quoteFonts.Do(func() {
		quoteFonts.regular, quoteFonts.err = opentype.Parse(goregular.TTF)
		if quoteFonts.err == nil {
			quoteFonts.bold, quoteFonts.err = opentype.Parse(gobold.TTF)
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
	Y, Height                      float64
}

func quoteLayout(sources []quoteSource, options quoteOptions, regular, bold font.Face, size float64) ([]quoteRenderBlock, float64) {
	y := 12.0
	var blocks []quoteRenderBlock
	for _, source := range sources {
		author := strings.Join(strings.Fields(source.Author.Name), " ")
		if author == "" {
			author = "Участник"
		}
		initial, _ := utf8.DecodeRuneInString(author)
		block := quoteRenderBlock{Author: quoteEllipsis(bold, author, 394), Initial: strings.ToUpper(string(initial)), Y: y}
		block.Lines = quoteWrap(regular, source.Text, 394)
		block.Height = 16 + size*1.3 + float64(len(block.Lines))*size*1.3 + 12
		if options.Context && source.Context.Text != "" {
			block.ContextAuthor = quoteEllipsis(bold, strings.Join(strings.Fields(source.Context.Author.Name), " "), 376)
			block.ContextLines = quoteWrap(regular, source.Context.Text, 376)
			if len(block.ContextLines) > 2 {
				block.ContextLines = block.ContextLines[:2]
				block.ContextLines[1] = quoteEllipsis(regular, block.ContextLines[1]+"…", 376)
			}
			block.Height += 12 + size*1.3*float64(len(block.ContextLines)+1)
		}
		blocks = append(blocks, block)
		y += block.Height + 10
	}
	return blocks, y + 2
}

func quoteRGB(hex string) (color.NRGBA, error) {
	value, ok := parseQuoteColor(hex)
	if !ok {
		return color.NRGBA{}, errors.New("неверный цвет цитаты")
	}
	n, err := strconv.ParseUint(value[1:], 16, 24)
	return color.NRGBA{R: uint8(n >> 16), G: uint8(n >> 8), B: uint8(n), A: 255}, err
}

func quoteNameColor(name string, light bool) color.NRGBA {
	// A visual palette index, not a security hash.
	index := 0
	for _, r := range name {
		index = (index*31 + int(r)) % 6
	}
	dark := []color.NRGBA{{105, 190, 255, 255}, {255, 167, 142, 255}, {144, 218, 158, 255}, {213, 173, 255, 255}, {255, 212, 128, 255}, {115, 220, 215, 255}}
	bright := []color.NRGBA{{20, 84, 139, 255}, {153, 54, 34, 255}, {24, 107, 45, 255}, {111, 50, 157, 255}, {132, 87, 0, 255}, {0, 105, 102, 255}}
	if light {
		return bright[index]
	}
	return dark[index]
}

func renderQuote(sources []quoteSource, options quoteOptions) ([]byte, error) {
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
	foreground := color.NRGBA{R: 244, G: 247, B: 250, A: 255}
	if light {
		foreground = color.NRGBA{R: 26, G: 32, B: 38, A: 255}
	}
	maxHeight := 512.0
	scale := 1.0
	if options.Format != "webp" {
		maxHeight = 1200
		scale = 1.5
	}
	var regular, bold font.Face
	var blocks []quoteRenderBlock
	var height, size float64
	for size = 22; size >= 14; size -= 2 {
		regular, bold, err = quoteFontFaces(size)
		if err != nil {
			return nil, fmt.Errorf("шрифт цитаты: %w", err)
		}
		blocks, height = quoteLayout(sources, options, regular, bold, size)
		if height <= maxHeight {
			break
		}
		regular.Close()
		bold.Close()
		regular, bold = nil, nil
	}
	if regular == nil {
		return nil, errors.New("текст не помещается; выберите меньше сообщений или PNG: /q p")
	}
	defer regular.Close()
	defer bold.Close()
	dc := gg.NewContext(int(512*scale), int(math.Ceil(height*scale)))
	dc.Scale(scale, scale)
	for _, block := range blocks {
		accent := quoteNameColor(block.Author, light)
		dc.SetColor(background)
		dc.DrawRoundedRectangle(64, block.Y, 436, block.Height, 16)
		dc.Fill()
		dc.SetColor(accent)
		dc.DrawCircle(30, block.Y+23, 21)
		dc.Fill()
		dc.SetFontFace(bold)
		dc.SetColor(color.NRGBA{R: 20, G: 30, B: 40, A: 255})
		dc.DrawStringAnchored(block.Initial, 30, block.Y+23, 0.5, 0.5)
		y := block.Y + 14 + size
		dc.SetColor(accent)
		dc.DrawString(block.Author, 80, y)
		y += size * 1.3
		if len(block.ContextLines) > 0 {
			dc.SetColor(accent)
			dc.DrawRoundedRectangle(80, y-size+4, 3, float64(len(block.ContextLines)+1)*size*1.3, 1)
			dc.Fill()
			dc.SetFontFace(bold)
			dc.DrawString(block.ContextAuthor, 92, y)
			y += size * 1.3
			dc.SetFontFace(regular)
			dc.SetColor(foreground)
			for _, line := range block.ContextLines {
				dc.DrawString(line, 92, y)
				y += size * 1.3
			}
			y += 12
		}
		dc.SetFontFace(regular)
		dc.SetColor(foreground)
		for _, line := range block.Lines {
			dc.DrawString(line, 80, y)
			y += size * 1.3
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
