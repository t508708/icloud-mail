package domain

import (
	"strings"
	"unicode"
)

// NormalizeMessageID preserves the case-sensitive local part and any angle brackets.
func NormalizeMessageID(raw string) string {
	id := strings.TrimSpace(raw)
	if strings.ContainsAny(id, "\r\n") {
		var b strings.Builder
		b.Grow(len(id))
		for {
			i := strings.IndexAny(id, "\r\n")
			if i < 0 {
				b.WriteString(id)
				break
			}
			b.WriteString(id[:i])
			id = strings.TrimLeftFunc(id[i:], unicode.IsSpace)
		}
		id = b.String()
	}
	if strings.IndexFunc(id, unicode.IsSpace) >= 0 {
		id = strings.Join(strings.Fields(id), " ")
	}
	start, end := 0, len(id)
	if strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">") {
		start, end = 1, end-1
	}
	at := strings.LastIndexByte(id, '@')
	if at <= start || at+1 >= end {
		return id
	}
	// net/mail may already have replaced a fold next to '@' with a space.
	local := strings.TrimSpace(id[start:at])
	host := strings.ToLower(strings.TrimSpace(id[at+1 : end]))
	if local == "" || host == "" || local == id[start:at] && host == id[at+1:end] {
		return id
	}
	return id[:start] + local + "@" + host + id[end:]
}
