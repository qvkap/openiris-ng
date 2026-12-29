package openiris

import (
	"bytes"
	"fmt"
	"time"

	"github.com/fogleman/gg"
)

var imgGenChan = make(chan struct{}, 3) // Max 3 concurrent generations

func generateActivityChart(userID int64, chatID int64) ([]byte, error) {
	select {
	case imgGenChan <- struct{}{}:
		defer func() { <-imgGenChan }()
	case <-time.After(2 * time.Second):
		return nil, fmt.Errorf("timeout")
	}

	const (
		W       = 760
		H       = 420
		Padding = 72
	)

	palette := irisChartColors(chatID)
	regular, bold, err := quoteFontFaces(14)
	if err != nil {
		return nil, err
	}
	defer regular.Close()
	defer bold.Close()
	dc := gg.NewContext(W, H)
	dc.SetFontFace(regular)
	dc.SetHexColor(palette.Background)
	dc.Clear()

	now := time.Now()
	start := now.AddDate(0, 0, -9)
	dates := make([]time.Time, 0, 10)
	var counts []int
	for i := 9; i >= 0; i-- {
		day := now.AddDate(0, 0, -i)
		dates = append(dates, day)
		d := day.Format("2006-01-02")
		var c int
		db.QueryRow("SELECT count FROM user_activity_history WHERE user_id = ? AND chat_id = ? AND date = ?", userID, chatID, d).Scan(&c)
		counts = append(counts, c)
	}

	maxCount := 0
	for _, c := range counts {
		if c > maxCount {
			maxCount = c
		}
	}
	if maxCount < 5 {
		maxCount = 5
	}

	total := 0
	best := 0
	for _, c := range counts {
		total += c
		if c > best {
			best = c
		}
	}

	dc.SetHexColor(palette.Text)
	dc.SetFontFace(bold)
	dc.DrawStringAnchored("Активность за последние 10 дней", float64(W)/2, 28, 0.5, 0.5)
	dc.SetFontFace(regular)
	dc.SetHexColor(palette.Muted)
	dc.DrawStringAnchored(
		fmt.Sprintf("Период: %s - %s | Всего сообщений: %d | Лучший день: %d",
			start.Format("02.01"), now.Format("02.01"), total, best),
		float64(W)/2, 48, 0.5, 0.5,
	)

	dc.SetHexColor(palette.Panel)
	dc.DrawRoundedRectangle(float64(Padding)-18, 62, float64(W-2*Padding+36), float64(H-Padding-42), 16)
	dc.Fill()

	dc.SetHexColor(palette.Grid)
	dc.SetLineWidth(1)
	for i := 0; i <= 5; i++ {
		y := float64(H-Padding) - float64(i)*float64(H-2*Padding)/5
		dc.DrawLine(Padding, y, float64(W-Padding), y)
		dc.Stroke()
		label := int(float64(maxCount) * float64(i) / 5)
		dc.SetHexColor(palette.Muted)
		dc.DrawStringAnchored(fmt.Sprintf("%d", label), Padding-24, y, 0.5, 0.5)
		dc.SetHexColor(palette.Grid)
	}
	for i := 0; i < len(counts); i++ {
		x := float64(Padding) + float64(i)*float64(W-2*Padding)/9
		dc.DrawLine(x, 70, x, float64(H-Padding))
		dc.Stroke()
	}

	dc.SetHexColor(palette.Accent + "2e")
	dc.MoveTo(float64(Padding), float64(H-Padding))
	for i := 0; i < len(counts); i++ {
		x := float64(Padding) + float64(i)*float64(W-2*Padding)/9
		y := float64(H-Padding) - float64(counts[i])/float64(maxCount)*float64(H-2*Padding)
		dc.LineTo(x, y)
	}
	dc.LineTo(float64(W-Padding), float64(H-Padding))
	dc.ClosePath()
	dc.Fill()

	dc.SetHexColor(palette.Accent)
	dc.SetLineWidth(4)
	for i := 0; i < len(counts); i++ {
		x := float64(Padding) + float64(i)*float64(W-2*Padding)/9
		y := float64(H-Padding) - float64(counts[i])/float64(maxCount)*float64(H-2*Padding)
		if i == 0 {
			dc.MoveTo(x, y)
			continue
		}
		dc.LineTo(x, y)
	}
	dc.Stroke()

	for i := 0; i < len(counts); i++ {
		x := float64(Padding) + float64(i)*float64(W-2*Padding)/9
		y := float64(H-Padding) - float64(counts[i])/float64(maxCount)*float64(H-2*Padding)
		dc.SetHexColor(palette.Accent)
		dc.DrawCircle(x, y, 6)
		dc.Fill()
		dc.SetHexColor(palette.Background)
		dc.DrawCircle(x, y, 2.5)
		dc.Fill()
		dc.SetHexColor(palette.Text)
		dc.DrawStringAnchored(fmt.Sprintf("%d", counts[i]), x, y-14, 0.5, 0.5)
		dc.SetHexColor(palette.Muted)
		dc.DrawStringAnchored(dates[i].Format("02.01"), x, float64(H-Padding+18), 0.5, 0.5)
	}

	var buf bytes.Buffer
	err = dc.EncodePNG(&buf)
	return buf.Bytes(), err
}
