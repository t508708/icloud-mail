package domain

import "testing"

func TestIsDirectICloudIMAPHost(t *testing.T) {
	for host, want := range map[string]bool{
		"imap.mail.me.com":            true,
		" IMAP.MAIL.ICLOUD.COM. ":     true,
		"p01-imap.mail.icloud.com.cn": true,
		"imap.example.net":            false,
		"imap.icloud.com.example.net": false,
		"imap.noticloud.com.cn":       false,
	} {
		if got := IsDirectICloudIMAPHost(host); got != want {
			t.Errorf("IsDirectICloudIMAPHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestUsesForwardedICloudIMAPShortUsername(t *testing.T) {
	for _, tc := range []struct {
		name, host, username string
		port                 int
		want                 bool
	}{
		{name: "short default", username: "owner"},
		{name: "short regional", host: "imap.mail.icloud.com.cn", username: "owner", port: 993},
		{name: "full direct", host: "imap.mail.icloud.com", username: "Owner@icloud.com", port: 993},
		{name: "different full address", username: "another@icloud.com", want: true},
		{name: "third-party short", host: "imap.example.net", username: "owner", want: true},
		{name: "non-default port", host: "imap.mail.icloud.com", username: "owner", port: 1993, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := Account{Email: "owner@icloud.com", IMAPHost: tc.host, IMAPUsername: tc.username, IMAPPort: tc.port}
			if got := UsesForwardedICloudIMAP(account); got != tc.want {
				t.Fatalf("UsesForwardedICloudIMAP = %v, want %v", got, tc.want)
			}
		})
	}
}
