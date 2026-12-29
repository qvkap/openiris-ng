package openiris

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mymmrac/telego"
)

// normalizeIrisCommand changes only the command line, never the payload below it.
func normalizeIrisCommand(text, botUsername string) string {
	text = strings.TrimSpace(text)
	for _, name := range []string{"ириска", "ирис"} {
		if len([]rune(text)) > len([]rune(name)) && strings.HasPrefix(strings.ToLower(text), name) {
			rest := text[len(name):]
			if r := []rune(rest)[0]; unicode.IsSpace(r) || r == ',' {
				text = strings.TrimSpace(strings.TrimPrefix(rest, ","))
				break
			}
		}
	}
	if strings.HasPrefix(text, "!") {
		n := len(text) - len(strings.TrimLeft(text, "!"))
		rest := strings.TrimSpace(text[n:])
		word := strings.ToLower(strings.SplitN(rest, " ", 2)[0])
		if n > 1 && n <= 4 && (word == "модер" || word == "админ") {
			text = fmt.Sprintf("+модер %d%s", n, rest[len(word):])
		} else {
			text = rest
		}
	} else if strings.HasPrefix(text, ".") || strings.HasPrefix(text, "/") {
		text = strings.TrimSpace(text[1:])
	}
	line, body, hasBody := strings.Cut(text, "\n")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	if command, recipient, ok := strings.Cut(fields[0], "@"); ok {
		if botUsername == "" || !strings.EqualFold(recipient, botUsername) {
			return ""
		}
		line = command + line[len(fields[0]):]
	}
	aliases := [][2]string{
		{"+админ иконка", "+админ иконка"}, // Not a +админ rank assignment.
		{"снять мут", "размут"}, {"снять все варны", "снять все варны"},
		{"разжаловать меня", "разжаловать меня"},
		{"ухожу в отставку", "разжаловать меня"}, {"снимаю полномочия", "разжаловать меня"},
		{"позвать админов", "созвать модеров"}, {"позвать модеров", "созвать модеров"}, {"созвать админов", "созвать модеров"},
		{"а судьи кто", "кто админ"}, {"кто здесь власть", "кто админ"},
		{"восстановить владельца", "восстановить создателя"}, {"восстановить права", "восстановить создателя"}, {"хозяин вернулся", "восстановить создателя"}, {"хв", "восстановить создателя"},
		{"удалить закладку", "-закладка"}, {"убрать закладку", "исключить закладку"},
		{"удалить все таймеры", "сбросить таймеры"},
		{"доступ команд", "дк"}, {"мой доступ команд", "мой дк"}, {"мдк", "мой дк"},
		{"предупреждение", "варн"}, {"пред", "варн"}, {"warn", "варн"},
		{"заткнуть", "мут"}, {"mute", "мут"}, {"unmute", "размут"}, {"говори", "размут"}, {"-мут", "размут"},
		{"ban", "бан"}, {"permban", "бан"}, {"чс", "бан"}, {"unban", "разбан"}, {"kick", "кик"},
		{"-варн", "снять варн"}, {"мои преды", "мои варны"}, {"муты", "мутлист"},
		{"staff", "кто админ"}, {"управляющие", "кто админ"}, {"админы", "кто админ"},
		{"+админ", "+модер"}, {"модер", "+модер"}, {"разжаловать", "снять"},
		{"профиль", "кто я"}, {"анкета", "кто я"}, {"help", "помощь"}, {"start", "помощь"},
	}
	for _, alias := range aliases {
		low := strings.ToLower(line)
		if low == alias[0] || strings.HasPrefix(low, alias[0]+" ") {
			line = alias[1] + line[len(alias[0]):]
			break
		}
	}
	if hasBody {
		return line + "\n" + body
	}
	return line
}

var irisDurationPart = regexp.MustCompile(`^(\d+)\s*([\p{L}]+)`)

func irisTimeUnit(unit string) time.Duration {
	switch strings.ToLower(unit) {
	case "с", "сек", "секунда", "секунды", "секунд", "s":
		return time.Second
	case "м", "мин", "минута", "минуты", "минут", "m":
		return time.Minute
	case "ч", "час", "часа", "часов", "h":
		return time.Hour
	case "д", "день", "дня", "дней", "ден", "сутки", "суток", "d":
		return 24 * time.Hour
	case "н", "нед", "неделя", "недели", "недель", "w":
		return 7 * 24 * time.Hour
	case "мес", "месяц", "месяца", "месяцев":
		return 30 * 24 * time.Hour
	case "г", "год", "года", "лет", "y":
		return 365 * 24 * time.Hour
	}
	return 0
}

// consumeIrisDuration also supports omitted counts ("неделя") and compound periods.
func consumeIrisDuration(input string) (time.Duration, string) {
	input = strings.TrimSpace(input)
	rest := input
	if strings.EqualFold(rest, "остыть") || strings.HasPrefix(strings.ToLower(rest), "остыть ") {
		return 10 * time.Minute, strings.TrimSpace(input[len("остыть"):])
	}
	var total time.Duration
	consumed := 0
	for rest != "" {
		match := irisDurationPart.FindStringSubmatch(rest)
		var amount int64 = 1
		var unit string
		n := 0
		if match != nil {
			var err error
			amount, err = strconv.ParseInt(match[1], 10, 64)
			if err != nil || amount == 0 {
				break
			}
			unit, n = match[2], len(match[0])
		} else {
			word := strings.Fields(rest)[0]
			unit, n = word, len(word)
		}
		multiplier := irisTimeUnit(unit)
		if multiplier == 0 || amount > (math.MaxInt64-int64(total))/int64(multiplier) {
			break
		}
		total += time.Duration(amount) * multiplier
		consumed += n
		next := rest[n:]
		trimmed := strings.TrimLeftFunc(next, unicode.IsSpace)
		consumed += len(next) - len(trimmed)
		rest = trimmed
	}
	return total, strings.TrimSpace(input[consumed:])
}

func telegramUserReference(identifier string) string {
	identifier = strings.TrimSpace(identifier)
	if u, err := url.Parse(identifier); err == nil {
		if u.Scheme == "tg" && u.Host == "user" {
			return u.Query().Get("id")
		}
		if (u.Scheme == "http" || u.Scheme == "https") && (u.Host == "t.me" || u.Host == "telegram.me") {
			return strings.Trim(u.Path, "/")
		}
	}
	return strings.TrimPrefix(identifier, "@")
}

// Keep Telegram's UTF-16 entity offsets valid after rewriting a command prefix.
// The unchanged suffix contains arguments and the full multiline payload.
func irisNormalizedMessage(msg *telego.Message, text string) *telego.Message {
	if msg.Text == text {
		return msg
	}
	copy := *msg
	copy.Text = text
	copy.Entities = nil
	original := strings.TrimSpace(msg.Text)
	leading := utf16Len(msg.Text) - utf16Len(strings.TrimLeftFunc(msg.Text, unicode.IsSpace))
	oldRunes, newRunes := []rune(original), []rune(text)
	common := 0
	for common < len(oldRunes) && common < len(newRunes) && oldRunes[len(oldRunes)-1-common] == newRunes[len(newRunes)-1-common] {
		common++
	}
	oldStart := utf16Len(string(oldRunes[:len(oldRunes)-common]))
	newStart := utf16Len(string(newRunes[:len(newRunes)-common]))
	oldEnd := utf16Len(original)
	for _, entity := range msg.Entities {
		start := max(entity.Offset-leading, oldStart)
		end := min(entity.Offset+entity.Length-leading, oldEnd)
		if start >= end {
			continue
		}
		entity.Offset = start - oldStart + newStart
		entity.Length = end - start
		copy.Entities = append(copy.Entities, entity)
	}
	return &copy
}
