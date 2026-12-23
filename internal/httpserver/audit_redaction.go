package httpserver

import (
	"encoding/json"
	"net"
	"strings"
)

func sensitiveAuditText(value string) bool {
	value = strings.ToLower(value)
	for _, marker := range []string{"password", "passwd", "secret", "token", "key", "cipher", "authorization", "bearer", "cookie", "密码", "密钥", "令牌"} {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

// 未结构化内容含敏感字段时整段隐藏，避免引号、空格或嵌套串绕过。
func redactAuditDetail(detail string) string {
	var value any
	if json.Unmarshal([]byte(detail), &value) == nil {
		value = redactAuditValue(value)
		encoded, err := json.Marshal(value)
		if err != nil || len(encoded) > 4096 {
			return "[REDACTED]"
		}
		return string(encoded)
	}
	if sensitiveAuditText(detail) {
		return "[REDACTED]"
	}
	runes := []rune(detail)
	return string(runes[:min(len(runes), 1024)])
}

func redactAuditValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if sensitiveAuditText(key) {
				v[key] = "[REDACTED]"
			} else {
				v[key] = redactAuditValue(child)
			}
		}
	case []any:
		for i := range v {
			v[i] = redactAuditValue(v[i])
		}
	case string:
		if sensitiveAuditText(v) {
			return "[REDACTED]"
		}
	}
	return value
}

func maskedAuditIP(raw string) string {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.Mask(net.CIDRMask(24, 32)).String() + "/24"
	}
	return ip.Mask(net.CIDRMask(48, 128)).String() + "/48"
}
