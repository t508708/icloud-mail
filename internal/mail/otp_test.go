package mail

import (
	"strings"
	"testing"
)

func TestOTPKeywordSentenceBreak(t *testing.T) {
	for _, tt := range []struct {
		text string
		want bool
	}{
		{"code for a.b@example.com: 123456", true},
		{"123456 for example.net verification code", true},
		{"code expired. 123456", false},
		{"123456.\nYour code", false},
		{"code.\u00a0123456", false},
		{"code! 123456", false},
	} {
		t.Run(tt.text, func(t *testing.T) {
			start := strings.Index(tt.text, "123456")
			if _, got := nearestOTPKeyword(tt.text, start, start+6); got != tt.want {
				t.Fatalf("keyword found = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOTPVisibleHTML(t *testing.T) {
	for _, tt := range []struct {
		name, html, want string
	}{
		{"implicit end", `<p style="display:none">code 111111<p>code 234567`, "234567"},
		{"hidden", `<div hidden>111111</div><div aria-hidden="true">222222</div><style>333333</style><p>456789</p>`, "456789"},
		{"digits", "<table><tr><td> 0 </td>\n<td>1</td><td><b>2</b></td><td>3</td><td>4</td><td>5</td></tr></table>", "012345"},
		{"columns", "<table><tr><td>123</td><td>456</td></tr></table>", ""},
		{"rows", "<table><tr><td>1<td>2<td>3<tr><td>4<td>5<td>6</table>", ""},
		{"adjacent", "<div>code <span>123</span><span>456</span></div>", "123456"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractOTP("", "", tt.html); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractOTPBoundaryNegativeRelaxationAndBridging(t *testing.T) {
	t.Run("legitimate real-world OTP formats are accepted", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			subject string
			text    string
			html    string
			want    string
		}{
			{
				name: "Europe does not falsely trigger eur negative keyword",
				text: "Your Europe login verification code is 482910.",
				want: "482910",
			},
			{
				name: "verify your phone number with verification code",
				text: "Enter your verification code to verify your phone number: 123456",
				want: "123456",
			},
			{
				name: "verification code for order with weak order colon",
				text: "Your verification code for order: 123456",
				want: "123456",
			},
			{
				name: "plain text period and blank line before standalone 6-digit code",
				text: "Enter this verification code on the sign-in screen.\n\n482910\n\nExpires in 10 minutes.",
				want: "482910",
			},
			{
				name: "plain text Chinese exclamation and CRLF before standalone code",
				text: "请使用下方验证码完成登录！\r\n\r\n  739104  \r\n10分钟内有效。",
				want: "739104",
			},
			{
				name: "HTML br break after period before standalone code",
				html: "<p>Enter your verification code.<br><br>271828<br>Expires soon.</p>",
				want: "271828",
			},
			{
				name: "HTML block exclamation before standalone code",
				html: "<p>Enter your verification code!</p><div>314159</div>",
				want: "314159",
			},
			{
				name:    "strong OTP subject enables cross-source standalone body code",
				subject: "您的登录验证码",
				text:    "您好，请及时输入以下内容：\n\n590123\n\n有效期 10 分钟。",
				want:    "590123",
			},
			{
				name:    "in-sentence body keyword outranks cross-source standalone number",
				subject: "Verification code",
				text:    "Account notice\n\n111111\n\nYour verification code is 654321.",
				want:    "654321",
			},
			{
				name:    "strong subject prefers standalone line over inline footer number",
				subject: "One-time passcode",
				text:    "Hello user, please enter:\n\n246810\n\nReference copy 987654 for archive.",
				want:    "246810",
			},
			{
				name: "strong negative prefix kills order number while keeping real code",
				text: "Your verification code for Order #941050 is 482910.",
				want: "482910",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := ExtractOTP(tc.subject, tc.text, tc.html); got != tc.want {
					t.Fatalf("ExtractOTP(%q, %q, %q) = %q, want %q", tc.subject, tc.text, tc.html, got, tc.want)
				}
			})
		}
	})

	t.Run("non-OTP identifiers remain rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			subject string
			text    string
			html    string
		}{
			{
				name: "strong prefix Order # rejected even with verification code in window",
				text: "Use this verification code for Order #941050",
			},
			{
				name:    "strong prefix Postal Code rejected even with strong OTP subject",
				subject: "Verification code",
				text:    "Postal Code 941050",
			},
			{
				name:    "strong Chinese order and postal prefixes rejected under strong subject",
				subject: "您的验证码",
				text:    "订单号：941050，邮编：100080",
			},
			{
				name: "weak negative phone without positive OTP keyword still rejected",
				text: "Contact support at phone 123456 during business hours.",
			},
			{
				name: "weak negative EUR with proper word boundaries still rejected without positive keyword",
				text: "Invoice settled for 123456 EUR today.",
			},
			{
				name:    "subject containing digits does not unlock cross-source body digits",
				subject: "Verification code notice 2026",
				text:    "Reference item:\n\n998877\n\nThank you.",
			},
			{
				name:    "generic weak subject word code does not unlock cross-source body digits",
				subject: "Code review summary",
				text:    "Build artifact:\n\n887766\n\nDone.",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := ExtractOTP(tc.subject, tc.text, tc.html); got != "" {
					t.Fatalf("expected empty OTP for %s, got %q", tc.name, got)
				}
			})
		}
	})
}
