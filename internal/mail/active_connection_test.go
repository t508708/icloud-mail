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

func TestArchiveCNFallbackPublishesClient(t *testing.T) {
	for _, native := range []bool{true, false} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			session := &activeConnection{ctx: ctx, accountID: 1, slot: make(chan struct{}, 1)}
			defer session.close()
			settings := fetchSettings{timeout: 2 * time.Second, connection: session}
			host, command := "imap.mail.me.com", "LOGIN"
			if native {
				host, command = "p12-imap.mail.icloud.com", "AUTHENTICATE ATOKEN"
				settings.nativeAuth = &NativeIMAPAuth{
					DSID: "123", MailToken: "fixture-token", MachineID: "fixture-machine",
					OneTimePassword: "fixture-otp", ClientInfo: "fixture-client",
				}
			}
			settings.nativeDeny = func(context.Context) error {
				t.Error("successful CN fallback must not record native denial")
				return nil
			}
			var hosts []string
			serverDone := make(chan error, 2)
			dial := func(_ context.Context, address, serverName string, _ fetchSettings) (*imapclient.Client, error) {
				hosts = append(hosts, serverName)
				if address != net.JoinHostPort(serverName, "1993") || len(hosts) > 2 {
					return nil, fmt.Errorf("unexpected endpoint %s (%s)", address, serverName)
				}
				clientConn, server := net.Pipe()
				t.Cleanup(func() { _ = server.Close() })
				_ = server.SetDeadline(time.Now().Add(3 * time.Second))
				client := imapclient.New(clientConn, nil)
				go func() {
					serverDone <- func() error {
						const caps = "[CAPABILITY IMAP4rev1 SASL-IR AUTH=ATOKEN]"
						if _, err := fmt.Fprint(server, "* OK "+caps+" ready\r\n"); err != nil {
							return err
						}
						line, err := bufio.NewReader(server).ReadString('\n')
						if err != nil {
							return err
						}
						tag, body, ok := strings.Cut(line, " ")
						if !ok || !strings.HasPrefix(body, command+" ") {
							return fmt.Errorf("expected IMAP command %s", command)
						}
						if serverName == cnICloudIMAPHost {
							session.mu.Lock()
							published := session.client == client
							session.mu.Unlock()
							if !published {
								_ = server.Close()
								return fmt.Errorf("CN client was not published before authentication")
							}
							_, err = fmt.Fprintf(server, "%s OK %s accepted\r\n", tag, caps)
						} else {
							_, err = fmt.Fprintf(server, "%s NO [AUTHENTICATIONFAILED] rejected\r\n", tag)
						}
						return err
					}()
				}()
				return client, nil
			}
			address := net.JoinHostPort(host, "1993")
			client, reused, release, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
			if err != nil {
				t.Fatal(err)
			}
			release(true)
			if reused || len(hosts) != 2 || hosts[0] != host || hosts[1] != cnICloudIMAPHost {
				t.Fatalf("reused=%t, dialed hosts=%v", reused, hosts)
			}
			for range 2 {
				if err := <-serverDone; err != nil {
					t.Fatal(err)
				}
			}
			borrowed, reused, release, err := leaseArchiveConnectionWithDial(ctx, 1, address, host, "fixture", "fixture-password", settings, dial)
			if err != nil {
				t.Fatal(err)
			}
			release(false)
			if borrowed != client || !reused || len(hosts) != 2 {
				t.Fatal("the next lease did not reuse the CN client")
			}
		})
	}
}
