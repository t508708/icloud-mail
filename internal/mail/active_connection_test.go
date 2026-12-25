package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func TestNativeIMAPHostForRegion(t *testing.T) {
	for _, tc := range []struct{ host, region, want string }{
		{"", "cn", cnICloudIMAPHost},
		{"imap.mail.me.com", "cn", cnICloudIMAPHost},
		{"p12-imap.mail.icloud.com", "cn", cnICloudIMAPHost},
		{"p12-imap.mail.icloud.com.cn", "cn", "p12-imap.mail.icloud.com.cn"},
		{"p12-imap.mail.icloud.com.cn", "global", "imap.mail.me.com"},
		{"p12-imap.mail.icloud.com", "global", "p12-imap.mail.icloud.com"},
		{"p12-imap.mail.icloud.com.cn", "", "p12-imap.mail.icloud.com.cn"},
		{"mail.example.test", "cn", "mail.example.test"},
	} {
		if got := NativeIMAPHostForRegion(tc.host, tc.region); got != tc.want {
			t.Errorf("NativeIMAPHostForRegion(%q, %q) = %q, want %q", tc.host, tc.region, got, tc.want)
		}
	}
}

func TestArchiveNeverFallsBackAcrossRegionToCN(t *testing.T) {
	for _, native := range []bool{true, false} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			session := &activeConnection{ctx: ctx, accountID: 1, slot: make(chan struct{}, 1)}
			defer session.close()
			settings := fetchSettings{timeout: 2 * time.Second, connection: session}
			host, command := "imap.mail.me.com", "LOGIN"
			refreshCalled := false
			if native {
				host, command = "p12-imap.mail.icloud.com", "AUTHENTICATE ATOKEN"
				settings.nativeAuth = &NativeIMAPAuth{
					AccountID: 1, DSID: "123", MailToken: "fixture-token",
					MachineID: "fixture-machine", OneTimePassword: "fixture-otp", ClientInfo: "fixture-client",
					LocalCache: true, Host: host, Port: 1993, Username: "fixture",
				}
				settings.nativeRefresh = func(context.Context) (NativeIMAPAuth, error) {
					refreshCalled = true
					return NativeIMAPAuth{
						AccountID: 1, DSID: "123", MailToken: "refreshed-token",
						MachineID: "fixture-machine", OneTimePassword: "fixture-otp-2", ClientInfo: "fixture-client",
						LocalCache: false, Host: host, Port: 1993, Username: "fixture",
					}, nil
				}
			}
			var hosts []string
			dial := func(_ context.Context, address, serverName string, _ fetchSettings) (*imapclient.Client, error) {
				hosts = append(hosts, serverName)
				if serverName == cnICloudIMAPHost {
					return nil, fmt.Errorf("global partition must never replay credentials to %s", cnICloudIMAPHost)
				}
				clientConn, server := net.Pipe()
				t.Cleanup(func() { _ = server.Close() })
				_ = server.SetDeadline(time.Now().Add(3 * time.Second))
				client := imapclient.New(clientConn, nil)
				attempt := len(hosts)
				go func() {
					const caps = "[CAPABILITY IMAP4rev1 SASL-IR AUTH=ATOKEN]"
					if _, err := fmt.Fprint(server, "* OK "+caps+" ready\r\n"); err != nil {
						return
					}
					line, err := bufio.NewReader(server).ReadString('\n')
					if err != nil {
						return
					}
					tag, body, ok := strings.Cut(line, " ")
					if !ok || !strings.HasPrefix(body, command+" ") {
						return
					}
					if native && attempt == 2 {
						_, _ = fmt.Fprintf(server, "%s OK %s accepted\r\n", tag, caps)
					} else {
						_, _ = fmt.Fprintf(server, "%s NO [AUTHENTICATIONFAILED] rejected\r\n", tag)
					}
				}()
				return client, nil
			}
			address := net.JoinHostPort(host, "1993")
			client, _, release, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
			if native {
				if err != nil {
					t.Fatalf("expected refreshed native auth on same partition to succeed, got %v", err)
				}
				if !refreshCalled {
					t.Fatalf("expected native auth failure to refresh token before failing")
				}
				release(true)
				if len(hosts) != 2 || hosts[0] != host || hosts[1] != host {
					t.Fatalf("expected same-partition retry on %s, got hosts=%v", host, hosts)
				}
				// Verify subsequent lease reuses the same-partition client.
				borrowed, reused, release2, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
				if err != nil {
					t.Fatalf("second lease failed: %v", err)
				}
				release2(false)
				if borrowed != client || !reused {
					t.Fatalf("expected reused client on second lease")
				}
			} else {
				if err == nil {
					release(false)
					t.Fatalf("expected password auth failure without CN fallback")
				}
				if len(hosts) != 1 || hosts[0] != host {
					t.Fatalf("expected single global attempt without CN replay, got hosts=%v", hosts)
				}
			}
		})
	}
}
