package store

import "unicode/utf8"

func truncateUTF8(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit && utf8.ValidString(value) {
		return value
	}
	if !utf8.ValidString(value) {
		value = string([]rune(value))
	}
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for len(value) > 0 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
