package autologincode

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)
var digitRuns = regexp.MustCompile(`[0-9]+`)

// 时间戳、日期与小数片段正则：在提取 6 位数字前剥离，防止 ISO 微秒（如 .482910Z）或金额小数被误认成验证码。
var (
	emailAddrRe      = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	isoTimestampRe   = regexp.MustCompile(`\b\d{4}[-/]\d{1,2}[-/]\d{1,2}[T\s]\d{1,2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:[Zz]|[+-]\d{2}:?\d{2})?\b`)
	timeOfDayRe      = regexp.MustCompile(`\b\d{1,2}:\d{2}:\d{2}(?:\.\d{1,9})?\b`)
	dateOnlyRe       = regexp.MustCompile(`\b(?:19|20)\d{2}[-/]\d{1,2}[-/]\d{1,2}\b`)
	decimalNumRe     = regexp.MustCompile(`\b\d+\.\d+\b`)
	appleShortCodeRe = regexp.MustCompile(`(?i)\bapple\s+(?:id|account)\s*[:：-]\s*[0-9]{6}(?:\b|$)`)
	// 屏蔽紧跟在业务干扰词后的数字，避免订单号/金额/运单号等被误判为验证码。
	noiseNumberRe = regexp.MustCompile(`(?i)(?:订单号|订单|訂單號|訂單|单号|單號|运单号|運單號|运单|運單|金额|金額|交易号|交易號|流水号|流水號|发票号|發票號|发票|發票|尾号|尾號|编号|編號|order(?:\s*(?:id|no|num|number))?|invoice(?:\s*(?:id|no|num|number))?|tracking(?:\s*(?:id|no|num|number))?|amount)\s*[:：#¥￥$]*\s*[0-9]+`)
	// 英文负向状态词边界匹配与明确无害短语过滤，避免 "No error"、"awaiting"、"unexpired"、"in error" 误杀真实验证码。
	benignNegativePhraseRe = regexp.MustCompile(`(?i)\b(?:no[\s_]+errors?|0\s+errors?|in\s+error|without\s+errors?)\b`)
	englishNegativeWordRe  = regexp.MustCompile(`(?i)\b(?:failed|invalid|expired|error|waiting|pending|no\s+code|not\s+received)\b`)
)

type stampCandidate struct {
	stamp    time.Time
	priority int
	depth    int
}

type candidates struct {
	codes   map[string]struct{}
	stamps  []stampCandidate
	invalid bool
}

func validVerificationCode(code string) bool {
	return sixDigits.MatchString(code) && code != "000000"
}

func parseResponse(body []byte) (Result, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return Result{}, ErrNoCode
	}
	if body[0] != '{' && body[0] != '[' {
		if sixDigits.Match(body) {
			if !validVerificationCode(string(body)) {
				return Result{}, ErrNoCode
			}
			return Result{Code: string(body)}, nil
		}
		if bytes.ContainsAny(body, "<>") {
			return Result{}, ErrInvalidResponse
		}
		code, ambiguous := textCode(string(body))
		if ambiguous {
			return Result{}, ErrInvalidResponse
		}
		if code == "" {
			return Result{}, ErrNoCode
		}
		return Result{Code: code}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return Result{}, ErrInvalidResponse
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return Result{}, ErrInvalidResponse
	}
	root, ok := value.(map[string]any)
	if !ok {
		return Result{}, ErrInvalidResponse
	}
	c := candidates{codes: make(map[string]struct{})}
	c.collect(root, 0)
	stamp, stampConflict := c.resolveStamp()
	if c.invalid || stampConflict || len(c.codes) > 1 {
		return Result{}, ErrInvalidResponse
	}
	for code := range c.codes {
		return Result{Code: code, ReceivedAt: stamp}, nil
	}
	return Result{}, ErrNoCode
}

func (c *candidates) resolveStamp() (*time.Time, bool) {
	if len(c.stamps) == 0 {
		return nil, false
	}
	// 按最高 priority 优先、同优先级选最浅 depth；仅在同最高 priority 且同 depth 下存在不等时间时判冲突。
	bestPriority := -1
	bestDepth := int(^uint(0) >> 1)
	for _, cand := range c.stamps {
		if cand.priority > bestPriority || (cand.priority == bestPriority && cand.depth < bestDepth) {
			bestPriority = cand.priority
			bestDepth = cand.depth
		}
	}
	var chosen *time.Time
	for _, cand := range c.stamps {
		if cand.priority != bestPriority || cand.depth != bestDepth {
			continue
		}
		if chosen == nil {
			t := cand.stamp
			chosen = &t
		} else if !chosen.Equal(cand.stamp) {
			return nil, true
		}
	}
	return chosen, false
}

func isEmptyPayloadValue(v any) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == ""
	case []any:
		return len(val) == 0
	case map[string]any:
		return len(val) == 0
	default:
		return false
	}
}

func isBenignStatusMessage(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	switch lower {
	case "", "ok", "success", "succeeded", "200", "0", "true", "done", "completed", "received",
		"no error", "no_error", "0 error", "0 errors", "without error",
		"成功", "获取成功", "正常", "已收到", "无错误":
		return true
	default:
		return false
	}
}

func isEnvelopeStatusCode(obj map[string]any) bool {
	hasEmptyPayload := false
	hasPendingMsg := false
	hasNonSuccessMsg := false
	for key, value := range obj {
		normalized := strings.ToLower(strings.ReplaceAll(key, "_", ""))
		switch normalized {
		case "data", "result", "payload":
			if isEmptyPayloadValue(value) {
				hasEmptyPayload = true
			}
		case "msg", "message", "status", "detail", "reason":
			if text, ok := value.(string); ok {
				if hasNegativeStatusMarker(text) {
					hasPendingMsg = true
				} else if !isBenignStatusMessage(text) {
					hasNonSuccessMsg = true
				}
			}
		}
	}
	return hasPendingMsg || (hasEmptyPayload && hasNonSuccessMsg)
}

func (c *candidates) collect(obj map[string]any, depth int) {
	if depth > 4 {
		c.invalid = true
		return
	}
	if failedResponse(obj) {
		return
	}
	envelopeStatus := isEnvelopeStatusCode(obj)
	for key, value := range obj {
		normalized := strings.ToLower(strings.ReplaceAll(key, "_", ""))
		switch normalized {
		case "code", "otp", "verificationcode", "verifycode", "smscode", "authcode":
			if normalized == "code" && envelopeStatus {
				continue
			}
			text, ok := value.(string)
			if !ok && normalized != "code" {
				if number, numeric := value.(json.Number); numeric {
					text, ok = number.String(), true
				}
			}
			trimmed := strings.TrimSpace(text)
			if ok && validVerificationCode(trimmed) {
				c.codes[trimmed] = struct{}{}
			}
		case "message", "msg", "sms", "smstext", "content", "text":
			if text, ok := value.(string); ok {
				code, ambiguous := textCode(text)
				if ambiguous {
					c.invalid = true
				}
				if code != "" {
					c.codes[code] = struct{}{}
				}
			}
		case "data", "result":
			if nested, ok := value.(map[string]any); ok {
				c.collect(nested, depth+1)
			}
			if text, ok := value.(string); ok {
				trimmed := strings.TrimSpace(text)
				if sixDigits.MatchString(trimmed) {
					if validVerificationCode(trimmed) {
						c.codes[trimmed] = struct{}{}
					}
				} else {
					code, ambiguous := textCode(text)
					if ambiguous {
						c.invalid = true
					}
					if code != "" {
						c.codes[code] = struct{}{}
					}
				}
			}
		case "smsreceivedat", "receivedat", "receivedtime", "arrivedat":
			if stamp := parseTimestamp(value); stamp != nil {
				c.stamps = append(c.stamps, stampCandidate{stamp: *stamp, priority: 4, depth: depth})
			}
		case "messagetime":
			if stamp := parseTimestamp(value); stamp != nil {
				c.stamps = append(c.stamps, stampCandidate{stamp: *stamp, priority: 3, depth: depth})
			}
		case "createtime", "createdat":
			if stamp := parseTimestamp(value); stamp != nil {
				c.stamps = append(c.stamps, stampCandidate{stamp: *stamp, priority: 2, depth: depth})
			}
		case "sentat":
			if stamp := parseTimestamp(value); stamp != nil {
				c.stamps = append(c.stamps, stampCandidate{stamp: *stamp, priority: 1, depth: depth})
			}
		case "timestamp", "time", "date", "ts":
			// 顶层服务器时间不是短信到达证据，仅采信嵌套字段中的通用时间戳。
			if depth == 0 {
				continue
			}
			if stamp := parseTimestamp(value); stamp != nil {
				c.stamps = append(c.stamps, stampCandidate{stamp: *stamp, priority: 0, depth: depth})
			}
		}
	}
}

func isZeroOrEmptyErrorValue(value any) bool {
	if value == nil {
		return true
	}
	switch v := value.(type) {
	case bool:
		return !v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "", "0", "false", "none", "null", "ok", "success":
			return true
		default:
			return false
		}
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i == 0
		}
		if f, err := v.Float64(); err == nil {
			return f == 0
		}
		return false
	case float64:
		return v == 0
	case int:
		return v == 0
	case int64:
		return v == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

func failedResponse(obj map[string]any) bool {
	for key, value := range obj {
		switch strings.ToLower(key) {
		case "success", "status", "ok":
			if boolean, ok := value.(bool); ok && !boolean {
				return true
			}
			if text, ok := value.(string); ok {
				switch strings.ToLower(strings.TrimSpace(text)) {
				case "false", "error", "failed", "failure":
					return true
				}
			}
		case "error", "errors", "err":
			if !isZeroOrEmptyErrorValue(value) {
				return true
			}
		}
	}
	return false
}

func hasNegativeStatusMarker(text string) bool {
	cleaned := emailAddrRe.ReplaceAllString(text, " ")
	cleaned = strings.ReplaceAll(cleaned, "无错误", " ")
	cleaned = strings.ReplaceAll(cleaned, "没有错误", " ")
	cleaned = benignNegativePhraseRe.ReplaceAllString(cleaned, " ")
	lower := strings.ToLower(cleaned)
	for _, marker := range []string{
		"失败", "错误", "已失效", "已过期", "暂无", "暂未收到", "未收到", "等待", "排队", "无验证码", "没有验证码", "尚未收到", "获取中", "请稍候",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return englishNegativeWordRe.MatchString(lower)
}

func hasPositiveCodeContext(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"验证码", "驗證碼", "安全码", "安全代码", "安全代碼",
		"账户代码", "帐户代码", "帳戶代碼", "动态码", "動態碼",
		"校验码", "校驗碼", "登录码", "登入碼",
		"登录代码", "登入代碼", "验证代码", "驗證代碼", "代码为", "代码是", "代碼為", "代碼是",
		"verification code", "security code", "apple id code", "apple account code",
		"sign-in code", "signin code", "login code", "your code is",
		"two-factor", "passcode", "otp",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return appleShortCodeRe.MatchString(text)
}

func stripNonCodeNumbers(text string) string {
	cleaned := emailAddrRe.ReplaceAllString(text, " ")
	cleaned = isoTimestampRe.ReplaceAllString(cleaned, " ")
	cleaned = timeOfDayRe.ReplaceAllString(cleaned, " ")
	cleaned = dateOnlyRe.ReplaceAllString(cleaned, " ")
	cleaned = decimalNumRe.ReplaceAllString(cleaned, " ")
	cleaned = noiseNumberRe.ReplaceAllString(cleaned, " ")
	return cleaned
}

func textCode(text string) (string, bool) {
	if strings.ContainsAny(text, "<>") {
		return "", false
	}
	if hasNegativeStatusMarker(text) {
		return "", false
	}
	cleaned := stripNonCodeNumbers(text)
	if !hasPositiveCodeContext(cleaned) {
		return "", false
	}
	codes := make(map[string]struct{})
	for _, digits := range digitRuns.FindAllString(cleaned, -1) {
		if validVerificationCode(digits) {
			codes[digits] = struct{}{}
		}
	}
	if len(codes) > 1 {
		return "", true
	}
	for code := range codes {
		return code, false
	}
	return "", false
}

func parseTimestamp(value any) *time.Time {
	var raw string
	switch v := value.(type) {
	case string:
		raw = strings.TrimSpace(v)
	case json.Number:
		raw = v.String()
	default:
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05Z07:00"} {
		if stamp, err := time.Parse(layout, raw); err == nil {
			return &stamp
		}
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		var stamp time.Time
		if n >= 1e12 && n < 1e14 {
			stamp = time.UnixMilli(n)
		} else if n >= 1e9 && n < 1e11 {
			stamp = time.Unix(n, 0)
		} else {
			return nil
		}
		return &stamp
	}
	return nil
}
