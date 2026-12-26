package mail

import (
	"strings"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"

	"icloud-api/internal/domain"
)

const (
	maxOTPHTMLInputBytes  = 2 << 20
	maxOTPPlainTextBytes  = 512 << 10
	otpKeywordWindowBytes = 160
)

var otpKeywords = []string{
	"verification code", "security code", "one-time", "one time", "otp", "verify", "code",
	"passcode", "pass code", "sign-in code", "signin code", "access code", "authorization code", "auth code",
	"verification pin", "security pin", "login pin", "one-time pin", "pin",
	"验证码", "校验码", "动态码", "安全码", "一次性密码", "一次性验证码", "确认码", "动态密码", "身份验证", "登录验证",
	"驗證碼", "驗證代碼", "安全代碼", "確認碼", "一次性驗證碼",
	"verification number", "confirmation code", "authentication code", "login code",
	"mã xác minh", "mã xác nhận", "mã bảo mật",
	"código de verificación", "código de seguridad", "código de confirmación",
	"código de verificação", "código de segurança", "código de confirmação",
	"code de vérification", "code de confirmation", "code de sécurité",
	"bestätigungscode", "sicherheitscode", "anmeldecode",
	"codice di verifica", "codice di sicurezza", "codice di conferma",
	"kode verifikasi", "kode konfirmasi", "kode keamanan",
	"doğrulama kodu", "güvenlik kodu", "onay kodu",
	"認証コード", "確認コード", "セキュリティコード", "인증 코드", "보안 코드",
	"رمز التحقق", "رمز التأكيد", "رمز الأمان",
	"код подтверждения", "код безопасности", "код входа",
}

var otpStrongSubjectKeywords = []string{
	"verification code", "security code", "one-time", "one time", "otp",
	"passcode", "pass code", "sign-in code", "signin code", "access code", "authorization code", "auth code",
	"verification pin", "security pin", "login pin", "one-time pin",
	"验证码", "校验码", "动态码", "安全码", "一次性密码", "一次性验证码", "确认码", "动态密码", "身份验证", "登录验证",
	"驗證碼", "驗證代碼", "安全代碼", "確認碼", "一次性驗證碼",
	"verification number", "confirmation code", "authentication code", "login code",
	"mã xác minh", "mã xác nhận", "mã bảo mật",
	"código de verificación", "código de seguridad", "código de confirmación",
	"código de verificação", "código de segurança", "código de confirmação",
	"code de vérification", "code de confirmation", "code de sécurité",
	"bestätigungscode", "sicherheitscode", "anmeldecode",
	"codice di verifica", "codice di sicurezza", "codice di conferma",
	"kode verifikasi", "kode konfirmasi", "kode keamanan",
	"doğrulama kodu", "güvenlik kodu", "onay kodu",
	"認証コード", "確認コード", "セキュリティコード", "인증 코드", "보안 코드",
	"رمز التحقق", "رمز التأكيد", "رمز الأمان",
	"код подтверждения", "код безопасности", "код входа",
}

// Strong negative identifier labels that explicitly tag a following number as
// an order, invoice, tracking, postal, ticket, or telephone/fax identifier.
var otpStrongNegativeKeywords = []string{
	"order #", "order no", "order id", "order number",
	"invoice #", "invoice no", "invoice id", "invoice number", "invoice:",
	"receipt #", "receipt no",
	"tracking #", "tracking no", "tracking number",
	"zip code", "zipcode", "postal code", "postcode", "zip:", "zip ",
	"ticket #", "ticket id", "case #", "case id",
	"ref #", "reference #", "reference no", "reference number",
	"tel:", "tel ", "fax:", "ext.", "ext ",
	"订单号", "订单编号", "运单号", "快递单号", "物流单号",
	"邮编", "邮政编码", "发票号", "发票代码", "客服热线",
}

// Ambiguous/weak negative terms that can legitimately co-occur with an OTP
// prompt (e.g. "verify your phone number: 123456" or "verification code for order: 123456").
var otpWeakNegativeKeywords = []string{
	"order:", "shipment",
	"phone:", "phone ",
	"total:", "subtotal", "amount:", "price:",
	"usd", "eur", "gbp", "cny", "rmb", "jpy",
	"金额", "合计", "电话",
}

type otpCandidate struct {
	value string
	score int
	order int
}

// ExtractOTP returns one bounded numeric code. A candidate must contain exactly
// six ASCII digits, must not touch another letter or number, and must be backed
// by a nearby OTP keyword (or strong subject context / ultra-minimal standalone
// code snippets).
func ExtractOTP(subject, textBody, htmlBody string) string {
	maskedSubject := maskURLsForOTP(subject)
	subjectHasStrongOTP := hasStrongSubjectOTPContext(strings.ToLower(maskedSubject))
	sources := []string{
		maskedSubject,
		bridgeStandaloneOTPLines(maskURLsForOTP(textBody)),
	}
	if strings.TrimSpace(htmlBody) != "" {
		plain := bridgeStandaloneOTPLines(maskURLsForOTP(readableHTMLText(htmlBody)))
		sources = append(sources, plain)
	}
	best := otpCandidate{score: -1}
	order := 0
	for sourceIndex, source := range sources {
		// Scan the same folded text used for keyword offsets: case folding can
		// change UTF-8 byte lengths (for example Turkish capital dotted I).
		source = strings.ToLower(source)
		for index := 0; index < len(source); {
			if source[index] < '0' || source[index] > '9' {
				_, size := utf8.DecodeRuneInString(source[index:])
				if size < 1 {
					size = 1
				}
				index += size
				continue
			}
			start := index
			for index < len(source) && source[index] >= '0' && source[index] <= '9' {
				index++
			}
			if !domain.IsSixDigitOTP(source[start:index]) || adjacentLetterOrNumber(source, start, index) {
				continue
			}
			if isLikelyNonOTPToken(source, start, index) {
				continue
			}
			windowStart := alignUTF8Start(source, max(0, start-otpKeywordWindowBytes))
			windowEnd := alignUTF8End(source, min(len(source), index+otpKeywordWindowBytes))
			window := source[windowStart:windowEnd]
			candStart := start - windowStart
			candEnd := index - windowStart
			posDist, posFound := nearestOTPKeyword(window, candStart, candEnd)
			negDist, negFound, strongPrefixNeg := nearestNegativeOTPKeyword(window, candStart, candEnd)
			if strongPrefixNeg {
				continue
			}
			if negFound && !posFound {
				continue
			}
			score := 100 - sourceIndex
			if posFound {
				// Keep in-sentence positive keyword matches well above cross-source
				// subject fallbacks even after soft negative penalties.
				score += 10_000 - min(posDist, 6_000)
				if negFound {
					if negDist <= posDist {
						score -= 2_000
					} else {
						score -= 1_000
					}
				}
			} else if sourceIndex > 0 && subjectHasStrongOTP {
				if isStandaloneLineToken(source, start, index) {
					score += 500
				} else {
					score += 200
				}
			} else if !isMinimalStandaloneOTPSource(source, start, index) {
				continue
			}
			candidate := otpCandidate{value: source[start:index], score: score, order: order}
			order++
			if candidate.score > best.score || candidate.score == best.score && candidate.order < best.order {
				best = candidate
			}
		}
	}
	return best.value
}

func hasStrongSubjectOTPContext(lowerSubject string) bool {
	if strings.TrimSpace(lowerSubject) == "" {
		return false
	}
	for i := 0; i < len(lowerSubject); i++ {
		if lowerSubject[i] >= '0' && lowerSubject[i] <= '9' {
			return false
		}
	}
	for _, keyword := range otpStrongSubjectKeywords {
		for offset := 0; offset <= len(lowerSubject); {
			idx := strings.Index(lowerSubject[offset:], keyword)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(keyword)
			offset = start + 1
			if isShortASCIIKeyword(keyword) && asciiKeywordBoundaryViolated(lowerSubject, start, end) {
				continue
			}
			return true
		}
	}
	return false
}

func isStandaloneLineToken(source string, start, end int) bool {
	lineStart := strings.LastIndexByte(source[:start], '\n')
	if lineStart < 0 {
		lineStart = 0
	} else {
		lineStart++
	}
	lineEnd := strings.IndexByte(source[end:], '\n')
	if lineEnd < 0 {
		lineEnd = len(source)
	} else {
		lineEnd += end
	}
	return strings.TrimSpace(source[lineStart:lineEnd]) == source[start:end]
}

// bridgeStandaloneOTPLines replaces a sentence-ending punctuation mark
// ('.', '。', '!', '！') immediately preceding a standalone 6-digit code line
// with ':' so sentence-break checks preserve keyword proximity across paragraph
// or line breaks (e.g. "Enter this verification code.\n\n482910\n\nExpires...").
func bridgeStandaloneOTPLines(input string) string {
	if !strings.ContainsAny(input, "\r\n") {
		return input
	}
	normalized := strings.ReplaceAll(input, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	changed := false
	for i, line := range lines {
		if !domain.IsSixDigitOTP(strings.TrimSpace(line)) {
			continue
		}
		prev := i - 1
		for prev >= 0 && strings.TrimSpace(lines[prev]) == "" {
			prev--
		}
		if prev < 0 {
			continue
		}
		trimmedPrev := strings.TrimRightFunc(lines[prev], unicode.IsSpace)
		if trimmedPrev == "" {
			continue
		}
		lastRune, size := utf8.DecodeLastRuneInString(trimmedPrev)
		switch lastRune {
		case '.', '。', '!', '！':
			lines[prev] = trimmedPrev[:len(trimmedPrev)-size] + ":"
			changed = true
		}
	}
	if !changed {
		return input
	}
	return strings.Join(lines, "\n")
}

func isMinimalStandaloneOTPSource(source string, start, end int) bool {
	trimmed := strings.TrimSpace(source)
	if len(trimmed) == 0 || len(trimmed) > 32 {
		return false
	}
	// Accept minimal standalone numeric cards (e.g. "<p>456789</p>" or digit
	// tables) where the visible text contains essentially only the code itself.
	if trimmed == source[start:end] {
		return true
	}
	return false
}

func asciiKeywordBoundaryViolated(s string, start, end int) bool {
	if start >= end {
		return false
	}
	first := rune(s[start])
	if (unicode.IsLetter(first) || unicode.IsNumber(first)) && start > 0 {
		prev, _ := utf8.DecodeLastRuneInString(s[:start])
		if unicode.IsLetter(prev) || unicode.IsNumber(prev) {
			return true
		}
	}
	last := rune(s[end-1])
	if (unicode.IsLetter(last) || unicode.IsNumber(last)) && end < len(s) {
		next, _ := utf8.DecodeRuneInString(s[end:])
		if unicode.IsLetter(next) || unicode.IsNumber(next) {
			return true
		}
	}
	return false
}

func isImmediateNegativePrefix(window string, end, candidateStart int) bool {
	if end > candidateStart || candidateStart-end > 12 {
		return false
	}
	between := strings.TrimSpace(window[end:candidateStart])
	if between == "" || between == "is" || between == "为" || between == "是" {
		return true
	}
	for _, r := range between {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return false
		}
	}
	return true
}

func nearestNegativeOTPKeyword(window string, candidateStart, candidateEnd int) (int, bool, bool) {
	best := 0
	found := false
	strongPrefix := false
	scan := func(keywords []string, strong bool) {
		for _, keyword := range keywords {
			for offset := 0; offset <= len(window); {
				index := strings.Index(window[offset:], keyword)
				if index < 0 {
					break
				}
				start := offset + index
				end := start + len(keyword)
				offset = start + 1
				if isShortASCIIKeyword(keyword) && asciiKeywordBoundaryViolated(window, start, end) {
					continue
				}
				distance := 0
				switch {
				case end <= candidateStart:
					if otpSentenceBreak(window, end, candidateStart) {
						continue
					}
					distance = candidateStart - end
					if strong && isImmediateNegativePrefix(window, end, candidateStart) {
						strongPrefix = true
					}
				case start >= candidateEnd:
					if otpSentenceBreak(window, candidateEnd, start) {
						continue
					}
					distance = start - candidateEnd + 32
				}
				if !found || distance < best {
					best, found = distance, true
				}
			}
		}
	}
	scan(otpStrongNegativeKeywords, true)
	scan(otpWeakNegativeKeywords, false)
	return best, found, strongPrefix
}

func alignUTF8Start(s string, pos int) int {
	for pos > 0 && pos < len(s) && !utf8.RuneStart(s[pos]) {
		pos--
	}
	return pos
}

func alignUTF8End(s string, pos int) int {
	for pos < len(s) && !utf8.RuneStart(s[pos]) {
		pos++
	}
	return pos
}

// isLikelyNonOTPToken filters CSS hex colors (#123456) and currency amounts
// ($123456.00) while preserving standalone 6-digit codes.
func isLikelyNonOTPToken(source string, start, end int) bool {
	if start > 0 {
		prev, _ := utf8.DecodeLastRuneInString(source[:start])
		switch prev {
		case '$', '¥', '€', '£', '₹':
			return true
		case '#':
			// Allow "code #123456" only when preceded by an OTP keyword nearby,
			// otherwise reject CSS color literals such as "color:#123456" or "color: #123456".
			prefixStart := max(0, start-24)
			prefix := strings.ToLower(source[prefixStart:start])
			if strings.Contains(prefix, "color") || strings.Contains(prefix, "background") || strings.Contains(prefix, "border") {
				return true
			}
		}
	}
	if end+2 < len(source) && source[end] == '.' && source[end+1] >= '0' && source[end+1] <= '9' && source[end+2] >= '0' && source[end+2] <= '9' {
		// Decimal currency/amount like 123456.00
		return true
	}
	return false
}

// maskURLsForOTP replaces URL bodies with spaces so 6-digit path segments or
// tracking query parameters inside plain-text links do not outscore real OTPs.
func maskURLsForOTP(input string) string {
	if !strings.Contains(input, "://") {
		return input
	}
	var b strings.Builder
	b.Grow(len(input))
	i := 0
	for i < len(input) {
		if (i+7 <= len(input) && strings.EqualFold(input[i:i+7], "http://")) ||
			(i+8 <= len(input) && strings.EqualFold(input[i:i+8], "https://")) {
			b.WriteByte(' ')
			for i < len(input) {
				r, size := utf8.DecodeRuneInString(input[i:])
				if size < 1 {
					size = 1
				}
				if unicode.IsSpace(r) || r == '"' || r == '\'' || r == '<' || r == '>' || r == ')' || r == ']' {
					break
				}
				i += size
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(input[i])
		i++
	}
	return b.String()
}

func adjacentLetterOrNumber(source string, start, end int) bool {
	if start > 0 {
		previous, _ := utf8.DecodeLastRuneInString(source[:start])
		if unicode.IsLetter(previous) || unicode.IsNumber(previous) {
			return true
		}
	}
	if end < len(source) {
		next, _ := utf8.DecodeRuneInString(source[end:])
		if unicode.IsLetter(next) || unicode.IsNumber(next) {
			return true
		}
	}
	return false
}

func otpSentenceBreak(window string, start, end int) bool {
	for i, r := range window[start:end] {
		switch r {
		case ';', '!', '?', '。', '；', '！', '？':
			return true
		case '.':
			next, _ := utf8.DecodeRuneInString(window[start+i+1:])
			if start+i+1 == len(window) || unicode.IsSpace(next) {
				return true
			}
		}
	}
	return false
}

func nearestOTPKeyword(window string, candidateStart, candidateEnd int) (int, bool) {
	best := 0
	found := false
	for _, keyword := range otpKeywords {
		for offset := 0; offset <= len(window); {
			index := strings.Index(window[offset:], keyword)
			if index < 0 {
				break
			}
			start := offset + index
			end := start + len(keyword)
			offset = start + 1
			if isShortASCIIKeyword(keyword) && adjacentLetterOrNumber(window, start, end) {
				continue
			}
			distance := 0
			switch {
			case end < candidateStart:
				if otpSentenceBreak(window, end, candidateStart) {
					continue
				}
				distance = candidateStart - end
			case start > candidateEnd:
				if otpSentenceBreak(window, candidateEnd, start) {
					continue
				}
				// Labels normally introduce a code. A reference number just
				// before the label must not outrank the number it introduces.
				// Codes preceding their label remain eligible as a fallback.
				distance = start - candidateEnd + 64
			}
			if !found || distance < best {
				best, found = distance, true
			}
		}
	}
	return best, found
}

func isShortASCIIKeyword(keyword string) bool {
	for i := 0; i < len(keyword); i++ {
		if keyword[i] >= 0x80 {
			return false
		}
	}
	return true
}

func readableHTMLText(source string) string {
	if len(source) > maxOTPHTMLInputBytes {
		source = source[:alignUTF8Start(source, maxOTPHTMLInputBytes)]
	}
	doc, err := xhtml.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	out := make([]byte, 0, min(len(source), 32<<10))
	pendingSpace := false
	pendingNewline := false
	var visit func(*xhtml.Node) bool
	visit = func(n *xhtml.Node) bool {
		if n.Type == xhtml.TextNode {
			for _, r := range n.Data {
				if unicode.IsSpace(r) {
					pendingSpace = true
					continue
				}
				if pendingSpace && len(out) > 0 {
					if len(out)+1 >= maxOTPPlainTextBytes {
						return false
					}
					if pendingNewline {
						out = append(out, '\n')
					} else {
						out = append(out, ' ')
					}
				}
				pendingSpace = false
				pendingNewline = false
				if len(out)+utf8.RuneLen(r) > maxOTPPlainTextBytes {
					return false
				}
				out = utf8.AppendRune(out, r)
			}
			return true
		}
		if n.Type == xhtml.ElementNode && (isOTPHTMLIgnoredTag(n.Data) || otpElementHidden(n.Attr)) {
			return true
		}
		lineBreak := n.Data == "br" || isOTPHTMLBlockTag(n.Data)
		block := lineBreak || n.Data == "td" || n.Data == "th"
		blockStart := len(out)
		if block {
			pendingSpace = true
			if lineBreak {
				pendingNewline = true
			}
		}
		prevDigit := false
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			before := len(out)
			if !visit(child) {
				return false
			}
			// Only join adjacent single-digit cells in the same row. A pair
			// of multi-digit invoice columns must remain separate.
			if n.Data == "tr" && child.Type == xhtml.ElementNode && (child.Data == "td" || child.Data == "th") {
				cell := out[before:]
				if len(cell) > 0 && (cell[0] == ' ' || cell[0] == '\n') {
					cell = cell[1:]
				}
				digit := len(cell) == 1 && cell[0] >= '0' && cell[0] <= '9'
				if prevDigit && digit {
					out = append(out[:before], cell[0])
				}
				prevDigit = digit
			} else if len(out) != before {
				prevDigit = false
			}
		}
		if block {
			// When a standalone 6-digit code block immediately follows a
			// sentence-ending block (e.g. "<p>Enter the code below.</p><p>123456</p>"),
			// bridge the trailing punctuation so keyword proximity is preserved.
			if blockStart > 0 && blockStart < len(out) {
				added := out[blockStart:]
				if len(added) > 0 && (added[0] == ' ' || added[0] == '\n') {
					added = added[1:]
				}
				if domain.IsSixDigitOTP(string(added)) {
					if out[blockStart-1] == '.' || out[blockStart-1] == '!' {
						out[blockStart-1] = ':'
					} else if blockStart >= 3 && (string(out[blockStart-3:blockStart]) == "。" || string(out[blockStart-3:blockStart]) == "！") {
						out = append(out[:blockStart-3], append([]byte(":"), out[blockStart:]...)...)
					}
				}
			}
			pendingSpace = true
			if lineBreak {
				pendingNewline = true
			}
		}
		return true
	}
	visit(doc)
	return string(out)
}

func otpElementHidden(attrs []xhtml.Attribute) bool {
	for _, attr := range attrs {
		switch attr.Key {
		case "hidden":
			return true
		case "aria-hidden":
			if strings.EqualFold(strings.TrimSpace(attr.Val), "true") {
				return true
			}
		case "style":
			if otpInlineStyleHidden(attr.Val) {
				return true
			}
		}
	}
	return false
}

func otpInlineStyleHidden(style string) bool {
	for decl := range strings.SplitSeq(style, ";") {
		prop, val, ok := strings.Cut(decl, ":")
		if !ok {
			continue
		}
		prop = strings.ToLower(strings.TrimSpace(prop))
		val = strings.ToLower(strings.TrimSpace(val))
		val = strings.TrimSpace(strings.TrimSuffix(val, "!important"))
		switch prop {
		case "display":
			if val == "none" {
				return true
			}
		case "visibility":
			if val == "hidden" || val == "collapse" {
				return true
			}
		case "opacity":
			if val == "0" {
				return true
			}
		case "font-size":
			if val == "0" || val == "0px" || val == "0pt" || val == "0em" || val == "0rem" || val == "0%" {
				return true
			}
		case "mso-hide":
			if val == "all" {
				return true
			}
		}
	}
	return false
}

func isOTPHTMLIgnoredTag(tag string) bool {
	switch tag {
	case "script", "style", "head", "title", "template", "svg", "canvas", "iframe", "noembed", "noframes", "textarea":
		return true
	default:
		return false
	}
}

func isOTPHTMLBlockTag(tag string) bool {
	switch tag {
	case "address", "article", "aside", "blockquote", "body", "caption", "center", "dd",
		"details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption", "figure",
		"footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hgroup", "hr",
		"html", "legend", "li", "main", "menu", "nav", "ol", "optgroup", "option", "p",
		"pre", "section", "summary", "table", "tbody", "tfoot", "thead", "tr", "ul":
		return true
	default:
		return false
	}
}
