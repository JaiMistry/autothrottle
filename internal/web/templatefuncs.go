package web

import (
	"fmt"
	"html/template"
	"strconv"
	"strings"

	"github.com/JaiMistry/autothrottle/internal/clients"
)

// templateFuncs are the helpers html/template doesn't ship. Kept few: real
// logic belongs in handlers, where it can be tested.
func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"host":            func() string { return host },
		"dict":            dict,
		"commas":          commas,
		"count":           count,
		"levelTone":       levelTone,
		"filterEmptyNote": filterEmptyNote,
		"mapkey":          mappingKey,
		"leadWords":       leadWords,
		"lastWord":        lastWord,
		"downloaderTypes": clients.Downloaders,
		"usernameTypes":   usernameTypes,
	}
}

// usernameTypes is the download client types whose form has a username.
func usernameTypes() string {
	var types []string
	for _, d := range clients.Downloaders() {
		if !d.PasswordOnly {
			types = append(types, d.Type)
		}
	}
	return strings.Join(types, " ")
}

// leadWords and lastWord split text at its last space, so a hint can be
// kept on the same line as the word before it.
func leadWords(s string) string {
	if i := strings.LastIndex(s, " "); i >= 0 {
		return s[:i+1]
	}
	return ""
}

func lastWord(s string) string {
	return s[strings.LastIndex(s, " ")+1:]
}

// dict builds a map inline, so a template can take named arguments.
func dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("dict needs an even number of arguments, got %d", len(pairs))
	}
	out := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict key %d is %T, want string", i, pairs[i])
		}
		out[key] = pairs[i+1]
	}
	return out, nil
}

// commas groups an integer with thousands separators, matching the
// design's toLocaleString() on every rate figure.
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// levelTone maps an event level onto the Badge tone that renders it.
func levelTone(level string) string {
	switch level {
	case "error":
		return "error"
	case "warn":
		return "warn"
	default:
		return "info"
	}
}

// filterEmptyNote says which filter came up empty.
func filterEmptyNote(level, search string) string {
	kind := ""
	if level != "" {
		kind = level + " "
	}
	if search != "" {
		return fmt.Sprintf("No %sevents match \u201c%s\u201d.", kind, search)
	}
	return fmt.Sprintf("No %sevents.", kind)
}
