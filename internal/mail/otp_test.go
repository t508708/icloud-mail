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
