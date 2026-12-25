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

func TestNormalizeIMAPEndpointBlocksInternalAddresses(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.100.100.200",
		"100.64.0.1",
		"0.0.0.0",
		"::1",
		"fe80::1",
		"fd00:ec2::254",
		"::ffff:127.0.0.1",
		"localhost",
		"sub.localhost",
	}
	for _, host := range blocked {
		if _, _, err := NormalizeIMAPEndpoint(host, 993); err == nil {
			t.Errorf("NormalizeIMAPEndpoint(%q, 993) unexpectedly succeeded", host)
		}
	}
	for _, host := range []string{"imap.mail.me.com", "imap.example.net", "8.8.8.8", "2606:4700:4700::1111"} {
		if _, _, err := NormalizeIMAPEndpoint(host, 993); err != nil {
			t.Errorf("NormalizeIMAPEndpoint(%q, 993) failed: %v", host, err)
		}
	}
}
