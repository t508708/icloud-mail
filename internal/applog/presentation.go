package applog

import (
	"regexp"
	"strings"
)

// Retain the leaf name for diagnosis without revealing deployment directories.
var localPathPattern = regexp.MustCompile(`(?:[A-Za-z]:\\[^\s"'<>]+|/(?:opt|app|var|root|home|tmp|srv|etc|usr|mnt|data|run|www|workspace|build|private)/[^\s"'<>;,)]*)`)

func RedactLocalPaths(value string) string {
	return localPathPattern.ReplaceAllStringFunc(value, func(path string) string {
		leaf := strings.LastIndexAny(strings.TrimRight(path, `/\`), `/\`)
		if leaf < 0 {
			return "[local]"
		}
		return "[local]/" + path[leaf+1:]
	})
}

// Category is derived before pagination so all retained matching logs contribute.
func EntryCategory(entry Entry) string {
	source := strings.ReplaceAll(entry.Source, `\`, "/")
	if strings.Contains(source, "/syncer/") || strings.HasPrefix(source, "syncer/") ||
		strings.Contains(source, "/hmesync/") || strings.HasPrefix(source, "hmesync/") ||
		strings.Contains(source, "/imap/") || strings.HasPrefix(source, "imap/") ||
		strings.Contains(source, "/forward_drain/") || strings.HasPrefix(source, "forward_drain/") {
		return "sync"
	}
	for key, value := range entry.Fields {
		if FieldKeyHasSuffix(key, "category") && strings.EqualFold(value, "sync") ||
			(FieldKeyHasSuffix(key, "sync_run_id") || FieldKeyHasSuffix(key, "sync_event")) && value != "" {
			return "sync"
		}
	}
	text := strings.ToLower(entry.Message)
	if strings.Contains(text, "同步") || strings.Contains(text, "sync") {
		return "sync"
	}
	for key, value := range entry.Fields {
		if FieldKeyHasSuffix(key, "operation") || FieldKeyHasSuffix(key, "component") || FieldKeyHasSuffix(key, "event") {
			value = strings.ToLower(value)
			if strings.Contains(value, "sync") || strings.Contains(value, "同步") {
				return "sync"
			}
		}
	}
	return "runtime"
}

func IsProbe(entry Entry) bool {
	text := strings.ToLower(entry.Message + " " + entry.Source)
	if strings.Contains(text, "probe") || strings.Contains(text, "healthcheck") || strings.Contains(text, "health_check") {
		return true
	}
	for key, value := range entry.Fields {
		key, value = strings.ToLower(key), strings.ToLower(value)
		if strings.Contains(key, "probe") || strings.Contains(value, "probe_recovery_user") || strings.Contains(value, "healthcheck") {
			return true
		}
	}
	return false
}

func EntrySummary(entry Entry) (string, string) {
	message := RedactLocalPaths(strings.TrimSpace(entry.Message))
	if message == "" {
		message = "运行日志事件"
	}
	if IsProbe(entry) {
		return "健康探针：" + message, "Health probe: " + message
	}
	return message, message
}
