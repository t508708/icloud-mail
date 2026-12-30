package domain

import "testing"

func TestNormalizeMessageID(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"", ""},
		{" \t\r\n ", ""},
		{"\t <Local.Part@EXAMPLE.COM>  ", "<Local.Part@example.com>"},
		{"LoCal@EXAMPLE.Org", "LoCal@example.org"},
		{"<A@B@FOO.Example>", "<A@B@foo.example>"},
		{"<A@EXAM\r\n \tPLE.COM>", "<A@example.com>"},
		{"<A\r@\n\tEXAMPLE.COM>", "<A@example.com>"},
		{"<A@ EXAMPLE.COM>", "<A@example.com>"},
		{"  No\t  Domain   ID ", "No Domain ID"},
		{"<Opaque>", "<Opaque>"},
	} {
		got := NormalizeMessageID(tc.raw)
		if got != tc.want || NormalizeMessageID(got) != got {
			t.Errorf("NormalizeMessageID(%q) = %q, want stable %q", tc.raw, got, tc.want)
		}
	}
}
