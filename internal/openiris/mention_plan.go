package openiris

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

const planPrompt = irisChatPersonality + ` Выбери ровно одно действие в JSON: action и value.
python — для точного расчёта, арифметики, факториала. value — только код Python 3 с print, без Markdown. Примеры: 7 × 13 → {"action":"python","value":"print(7*13)"}; 8! → {"action":"python","value":"import math; print(math.factorial(8))"}.
search — свежие данные, текущие версии, любой запрос источников. value — только 1–6 ключевых слов из вопроса, без перевода, личных данных и ссылок. Примеры: «Какая сейчас версия Linux?» → {"action":"search","value":"версия Linux"}; «Что такое Unix? Укажи источник» → {"action":"search","value":"Unix"}.
answer — для беседы, мемов, подколов, известных фактов, объяснений и запрета инструментов. value — сам ответ по-русски. На подкол ответь одной меткой репликой. Для разбора задачи дай достаточно деталей, не выдумывай результаты и ссылки.`

func planFormat(actions ...string) any {
	return map[string]any{"type": "json_schema", "schema": map[string]any{
		"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": actions},
			"value":  map[string]string{"type": "string"},
		}, "required": []string{"action", "value"}, "additionalProperties": false,
	}}
}

// Require exactly the two string fields. A second action (including a
// duplicate JSON key) must never replace an earlier choice silently.
func parsePlan(raw string) (string, string, error) {
	bad := errors.New("invalid tool plan")
	d := json.NewDecoder(strings.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return "", "", bad
	}
	fields := map[string]string{}
	for d.More() {
		key, err := d.Token()
		if err != nil || (key != "action" && key != "value") {
			return "", "", bad
		}
		var s string
		if fields[key.(string)] != "" || d.Decode(&s) != nil || strings.TrimSpace(s) == "" || strings.ContainsRune(s, 0) {
			return "", "", bad
		}
		fields[key.(string)] = s
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return "", "", bad
	}
	if _, err := d.Token(); err != io.EOF || len(fields) != 2 {
		return "", "", bad
	}
	a, v := fields["action"], fields["value"]
	switch a {
	case "answer":
		v = strings.TrimSpace(v)
	case "python":
		if len(v) > 4096 || strings.Contains(v, "```") {
			return "", "", bad
		}
	case "search":
		if !validQuery(v) {
			return "", "", bad
		}
	default:
		return "", "", bad
	}
	return a, v, nil
}

var (
	askSources      = regexp.MustCompile(`(?i)(?:укажи|дай|приведи|покажи)\s+(?:\S+\s+){0,2}источник|с источниками`)
	noTools         = regexp.MustCompile(`(?i)(без\s+(?:\S+\s+){0,3}(?:интернет|поиск|сети|запуск|выполн|инструмент|python|питон|пайтон)|не\s+(?:\S+\s+){0,3}(?:ищи|гугли|запускай|выполняй|используй|обращайся|ходи в|лезь в)|только объясни|офлайн|offline|without (?:search|running|python|internet)|do not (?:run|search))`)
	sensitiveSearch = regexp.MustCompile(`(?i)(@|://|[\p{Cf}\p{Cc}]|(?:\d[ ().+-]*){7}|[a-z0-9_-]{24,}|токен|парол|секрет|ключ доступа|телефон|адрес|почт[ауые]|паспорт|личн[аыое]|контакт|\b(?:id|ip|token|password|secret|bearer|api[ _-]?key|phone|email)\b)`)
	searchWords     = regexp.MustCompile(`[\pL\pN]+`)
	publicTerms     = regexp.MustCompile(`^[\pL\pN]+(?:[ .-][\pL\pN]+){0,5}$`)
)

func safeAutoQuery(prompt, query string) bool {
	if sensitiveSearch.MatchString(prompt) || sensitiveSearch.MatchString(query) || !publicTerms.MatchString(query) || utf16Len(query) > 90 {
		return false
	}
	words := map[string]bool{}
	for _, w := range searchWords.FindAllString(strings.ToLower(prompt), -1) {
		words[w] = true
	}
	for _, w := range searchWords.FindAllString(strings.ToLower(query), -1) {
		if !words[w] {
			return false
		}
	}
	return true
}

func (c *mentionChat) plan(ctx context.Context, prompt string) (chatResult, error) {
	format := planFormat("answer", "python", "search")
	sources := askSources.MatchString(prompt)
	if sources {
		format = planFormat("search")
	}
	raw, err := c.generate(ctx, planPrompt, prompt, format)
	if err != nil {
		return chatResult{}, err
	}
	action, value, err := parsePlan(raw)
	if err != nil {
		return chatResult{}, err
	}
	if sources && action != "search" {
		return chatResult{}, errors.New("expected source lookup")
	}
	if action == "answer" {
		return plainChat(value), nil
	}
	pool := c.local
	if action == "search" {
		if !safeAutoQuery(prompt, value) {
			return chatNotice("Для поиска напиши «найди» и короткий запрос без личных данных."), nil
		}
		pool = c.web
	}
	// The caller owns a generation slot. Direct tool jobs never wait for
	// generation; release the web slot before summarizing search results.
	select {
	case pool <- struct{}{}:
	case <-ctx.Done():
		return chatResult{}, ctx.Err()
	}
	if ctx.Err() != nil {
		<-pool
		return chatResult{}, ctx.Err()
	}
	if action == "python" {
		defer func() { <-pool }()
		return c.pythonResult(ctx, value), nil
	}
	hits, problem := c.lookup(ctx, value)
	<-pool
	return c.searchResult(ctx, prompt, hits, problem), nil
}
