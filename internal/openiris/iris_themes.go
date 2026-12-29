package openiris

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/mymmrac/telego"
)

// The five forms use the same keys as the Iris multiline input format.
type irisRankForms struct {
	I  string `json:"и"`
	R  string `json:"р"`
	D  string `json:"д"`
	T  string `json:"т"`
	MN string `json:"мн"`
}

type irisTheme struct {
	Names map[string]irisRankForms
	Icon  string
	Chart int
}

type irisRankTheme struct {
	Name  string
	Ranks [6]irisRankForms
}

// Local alternatives, not a copy of Iris's remotely managed theme catalogue.
var irisRankThemes = []irisRankTheme{
	{Name: "стандартная"}, // 0 restores the administrator's cfg.kdl titles.
	{Name: "космос", Ranks: [6]irisRankForms{
		{"путешественник", "путешественника", "путешественнику", "путешественником", "путешественники"},
		{"кадет", "кадета", "кадету", "кадетом", "кадеты"},
		{"пилот", "пилота", "пилоту", "пилотом", "пилоты"},
		{"капитан", "капитана", "капитану", "капитаном", "капитаны"},
		{"командор", "командора", "командору", "командором", "командоры"},
		{"адмирал", "адмирала", "адмиралу", "адмиралом", "адмиралы"},
	}},
	{Name: "королевство", Ranks: [6]irisRankForms{
		{"житель", "жителя", "жителю", "жителем", "жители"},
		{"стражник", "стражника", "стражнику", "стражником", "стражники"},
		{"рыцарь", "рыцаря", "рыцарю", "рыцарем", "рыцари"},
		{"барон", "барона", "барону", "бароном", "бароны"},
		{"герцог", "герцога", "герцогу", "герцогом", "герцоги"},
		{"монарх", "монарха", "монарху", "монархом", "монархи"},
	}},
}

type irisChartPalette struct {
	Name, Background, Panel, Text, Muted, Grid, Accent string
}

var irisChartThemes = []irisChartPalette{
	{"светлая", "#f7fafc", "#e0e8f2", "#242b38", "#6b788a", "#ccd6e3", "#298fe8"},
	{"тёмная", "#17212b", "#202e3c", "#f0f4f8", "#a4b5c6", "#3a4c5e", "#64b5f6"},
	{"лесная", "#edf5ed", "#dcebdc", "#193b29", "#526e58", "#b4cdb7", "#28834b"},
	{"сливовая", "#291f33", "#382a45", "#f9edff", "#c5aacd", "#594369", "#da99f5"},
}

func defaultIrisTheme() irisTheme {
	appCfgMu.RLock()
	titles := cloneRanks(appCfg.Ranks)
	appCfgMu.RUnlock()
	theme := irisTheme{Names: make(map[string]irisRankForms), Icon: "⭐️"}
	for rank, fallback := range defaultRanks() {
		title := titles[rank]
		if title == "" {
			title = fallback
		}
		theme.Names[strconv.Itoa(rank)] = irisRankForms{title, title, title, title, title}
	}
	theme.Names["ранг"] = irisRankForms{"ранг", "ранга", "рангу", "рангом", "ранги"}
	theme.Names["должность"] = irisRankForms{"модератор", "модератора", "модератору", "модератором", "модераторы"}
	return theme
}

func loadIrisTheme(database *sql.DB, chatID int64) (irisTheme, error) {
	theme := defaultIrisTheme()
	if database == nil {
		return theme, nil
	}
	rows, err := database.Query(`SELECT setting,value FROM iris_defaults WHERE chat_id=? AND setting LIKE 'theme.%'`, chatID)
	if err != nil {
		return theme, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return theme, err
		}
		switch key {
		case "theme.icon":
			theme.Icon = value
		case "theme.chart":
			if n, err := strconv.Atoi(value); err == nil && n >= 0 && n < len(irisChartThemes) {
				theme.Chart = n
			}
		default:
			key = strings.TrimPrefix(key, "theme.rank.")
			if _, ok := theme.Names[key]; !ok {
				continue
			}
			var forms irisRankForms
			if err := json.Unmarshal([]byte(value), &forms); err != nil {
				return theme, fmt.Errorf("повреждены названия рангов: %w", err)
			}
			theme.Names[key] = forms
		}
	}
	return theme, rows.Err()
}

func irisRankTitle(chatID int64, rank int) string {
	theme, _ := loadIrisTheme(db, chatID)
	return theme.rankForms(rank).I
}

func (theme irisTheme) rankForms(rank int) irisRankForms {
	if forms, ok := theme.Names[strconv.Itoa(rank)]; ok {
		return forms
	}
	return theme.Names["0"]
}

func irisChartColors(chatID int64) irisChartPalette {
	theme, _ := loadIrisTheme(db, chatID)
	return irisChartThemes[theme.Chart]
}

func irisThemeCommandKey(text string) string {
	line, body, _ := strings.Cut(strings.ToLower(text), "\n")
	line = strings.TrimSpace(line)
	if line == "темы" || line == "темы графиков" || (line == "модераторы названия" && strings.TrimSpace(body) == "") {
		return "themes_view"
	}
	if irisStarts(line, "темы", "модераторы названия", "+иконка модераторов", "-иконка модераторов", "+админ иконка", "-админ иконка", "+иконка хэллоуин", "+тема графиков") {
		return "themes"
	}
	return ""
}

func parseIrisRankNames(body string) (map[string]irisRankForms, error) {
	names := make(map[string]irisRankForms)
	if utf16Len(body) > 3500 {
		return nil, errors.New("слишком длинные названия рангов")
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, errors.New("формат строки: 1 и=модератор;р=модератора;д=модератору;т=модератором;мн=модераторы")
		}
		key := strings.ToLower(fields[0])
		if key != "ранг" && key != "должность" && (len(key) != 1 || key[0] < '0' || key[0] > '5') {
			return nil, errors.New("допустимы ранги 0…5, «ранг» и «должность»")
		}
		if _, exists := names[key]; exists {
			return nil, fmt.Errorf("строка %s повторяется", key)
		}
		forms := make(map[string]string)
		for _, pair := range strings.Split(strings.TrimSpace(line[len(fields[0]):]), ";") {
			form, value, ok := strings.Cut(pair, "=")
			form, value = strings.ToLower(strings.TrimSpace(form)), strings.TrimSpace(value)
			if !ok || !irisValidThemeText(value) || (form != "и" && form != "р" && form != "д" && form != "т" && form != "мн") {
				return nil, errors.New("нужны формы и, р, д, т, мн; каждая — 1…64 UTF-16 символа без управляющих знаков")
			}
			if _, exists := forms[form]; exists {
				return nil, fmt.Errorf("форма %s повторяется", form)
			}
			forms[form] = value
		}
		if len(forms) != 5 {
			return nil, errors.New("укажите все пять форм: и, р, д, т, мн")
		}
		names[key] = irisRankForms{forms["и"], forms["р"], forms["д"], forms["т"], forms["мн"]}
	}
	return names, nil
}

func irisValidThemeText(text string) bool {
	if text == "" || utf16Len(text) > 64 {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) || (unicode.Is(unicode.Cf, r) && r != '\u200d') {
			return false
		}
	}
	return true
}

func saveIrisRankNames(database *sql.DB, chatID int64, names map[string]irisRankForms, reset bool) error {
	tx, err := database.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if reset {
		if _, err := tx.Exec(`DELETE FROM iris_defaults WHERE chat_id=? AND setting LIKE 'theme.rank.%'`, chatID); err != nil {
			return err
		}
	}
	for key, forms := range names {
		value, err := json.Marshal(forms)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO iris_defaults(chat_id,setting,value) VALUES(?,?,?) ON CONFLICT(chat_id,setting) DO UPDATE SET value=excluded.value`, chatID, "theme.rank."+key, string(value)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func saveIrisThemeSetting(chatID int64, key, value string) error {
	_, err := db.Exec(`INSERT INTO iris_defaults(chat_id,setting,value) VALUES(?,?,?) ON CONFLICT(chat_id,setting) DO UPDATE SET value=excluded.value`, chatID, "theme."+key, value)
	return err
}

func handleIrisThemes(bot *telego.Bot, msg *telego.Message, text string) error {
	line, body, hasBody := strings.Cut(text, "\n")
	line = strings.TrimSpace(line)
	low := strings.ToLower(line)
	chatID := msg.Chat.ID
	if low != "модераторы названия" && hasBody {
		return errors.New("эта команда не принимает текст с новой строки")
	}
	if low != "модераторы названия" && irisStarts(low, "модераторы названия") {
		return errors.New("названия задаются с новой строки после «модераторы названия»")
	}
	switch {
	case low == "темы":
		var out strings.Builder
		out.WriteString("Темы модераторов OpenIris (локальный каталог):\n")
		for n, theme := range irisRankThemes {
			fmt.Fprintf(&out, "%d — %s\n", n, theme.Name)
		}
		out.WriteString("Установка: !темы {номер или название}. 0 возвращает названия из cfg.kdl. Права и номера рангов не меняются.")
		sendMsgPlain(bot, chatID, out.String())
		return nil
	case low == "темы графиков":
		theme, err := loadIrisTheme(db, chatID)
		if err != nil {
			return err
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Темы графиков OpenIris; текущая: %d — %s\n", theme.Chart, irisChartThemes[theme.Chart].Name)
		for n, palette := range irisChartThemes {
			fmt.Fprintf(&out, "%d — %s\n", n, palette.Name)
		}
		out.WriteString("Установка: +тема графиков {номер}. Применяется к новым графикам активности и биржи сразу.")
		sendMsgPlain(bot, chatID, out.String())
		return nil
	case low == "модераторы названия":
		if strings.TrimSpace(body) != "" {
			names, err := parseIrisRankNames(body)
			if err != nil {
				return err
			}
			if err := saveIrisRankNames(db, chatID, names, false); err != nil {
				return err
			}
		}
		theme, err := loadIrisTheme(db, chatID)
		if err != nil {
			return err
		}
		var out strings.Builder
		out.WriteString("Модераторы названия\n")
		for _, key := range []string{"0", "1", "2", "3", "4", "5", "ранг", "должность"} {
			f := theme.Names[key]
			fmt.Fprintf(&out, "%s и=%s;р=%s;д=%s;т=%s;мн=%s\n", key, f.I, f.R, f.D, f.T, f.MN)
		}
		sendMsgPlain(bot, chatID, strings.TrimSpace(out.String()))
		return nil
	case irisStarts(low, "темы"):
		choice := strings.TrimSpace(strings.TrimPrefix(low, "темы"))
		index := -1
		for n, theme := range irisRankThemes {
			if choice == strconv.Itoa(n) || choice == theme.Name {
				index = n
			}
		}
		if index < 0 {
			return errors.New("неизвестная тема; список: !темы")
		}
		names := make(map[string]irisRankForms)
		if index != 0 {
			for rank, forms := range irisRankThemes[index].Ranks {
				names[strconv.Itoa(rank)] = forms
			}
		}
		if err := saveIrisRankNames(db, chatID, names, true); err != nil {
			return err
		}
	case irisStarts(low, "+тема графиков"):
		n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(low, "+тема графиков")))
		if err != nil || n < 0 || n >= len(irisChartThemes) {
			return errors.New("неизвестная тема; список: !темы графиков")
		}
		if err := saveIrisThemeSetting(chatID, "chart", strconv.Itoa(n)); err != nil {
			return err
		}
	default:
		icon := ""
		switch {
		case low == "-иконка модераторов" || low == "-админ иконка":
			icon = "⭐️"
		case low == "+иконка хэллоуин":
			icon = "💀"
		default:
			for _, prefix := range []string{"+иконка модераторов", "+админ иконка"} {
				if irisStarts(low, prefix) {
					icon = strings.TrimSpace(line[len(prefix):])
				}
			}
			if !irisValidThemeIcon(icon) {
				return errors.New("укажите эмодзи: +иконка модераторов 🛡️ (до 32 UTF-16 символов)")
			}
		}
		if err := saveIrisThemeSetting(chatID, "icon", icon); err != nil {
			return err
		}
	}
	sendMsgPlain(bot, chatID, "✅ | Оформление обновлено. Права и номера рангов не изменены.")
	return nil
}

func irisValidThemeIcon(icon string) bool {
	if icon == "" || utf16Len(icon) > 32 {
		return false
	}
	visible := false
	keycap := strings.ContainsRune(icon, '\u20e3')
	for _, r := range icon {
		if unicode.IsSymbol(r) {
			visible = true
			continue
		}
		if unicode.Is(unicode.Mn, r) || r == '\u200d' || (r >= 0xe0020 && r <= 0xe007f) {
			continue
		}
		if keycap && (r >= '0' && r <= '9' || r == '#' || r == '*' || r == '\u20e3') {
			visible = true
			continue
		}
		return false
	}
	return visible
}
