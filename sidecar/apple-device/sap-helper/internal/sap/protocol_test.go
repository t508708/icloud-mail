package sap

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"howett.net/plist"
)

func TestResolveUserAgentDynamic(t *testing.T) {
	if got := ResolveUserAgent("CustomStore/1.0 Darwin/24.1.0", "15.1"); got != "CustomStore/1.0 Darwin/24.1.0" {
		t.Fatalf("expected explicit UA, got %q", got)
	}
	gotDefault := ResolveUserAgent("", "")
	if !strings.HasPrefix(gotDefault, "Configurator/2.18 ") || !strings.Contains(gotDefault, "AppleWebKit/0621.1.15.11.10") {
		t.Fatalf("expected Configurator/2.18 default UA, got %q", gotDefault)
	}
	got14 := ResolveUserAgent("", "14.6.1")
	if !strings.HasPrefix(got14, "Configurator/2.18 ") || !strings.Contains(got14, "OS X 14.6.1") || !strings.Contains(got14, "23G93") || !strings.Contains(got14, "AppleWebKit/0621.1.15.11.10") {
		t.Fatalf("expected macOS 14 synthesized Configurator/2.18 UA, got %q", got14)
	}
	got15 := ResolveUserAgent("", "15.2")
	if !strings.HasPrefix(got15, "Configurator/2.18 ") || !strings.Contains(got15, "OS X 15.2") || !strings.Contains(got15, "24C101") || !strings.Contains(got15, "AppleWebKit/0621.1.15.11.10") {
		t.Fatalf("expected macOS 15 synthesized Configurator/2.18 UA, got %q", got15)
	}
	// CRLF injection must be rejected and fall back cleanly to Configurator/2.18.
	gotSafe := ResolveUserAgent("Bad\r\nUA", "15.2")
	if strings.ContainsAny(gotSafe, "\r\n") || !strings.HasPrefix(gotSafe, "Configurator/2.18 ") {
		t.Fatalf("UA contains CR/LF or wrong product: %q", gotSafe)
	}
}

type protocolRoundTripper func(*http.Request) (*http.Response, error)

func (f protocolRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type protocolBody struct {
	io.Reader
	closed bool
}

func (b *protocolBody) Close() error { b.closed = true; return nil }

type protocolErrorReader struct{}

func (protocolErrorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestSetupProtocolBoundsAndClosesEveryBody(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		reader  io.Reader
		wantErr bool
	}{
		{"ok", 200, strings.NewReader("ok"), false},
		{"oversize", 200, strings.NewReader(strings.Repeat("x", int(maxSetupBody)+1)), true},
		{"read-error", 200, protocolErrorReader{}, true},
		{"status", 503, strings.NewReader("busy"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &protocolBody{Reader: tc.reader}
			client := &http.Client{Transport: protocolRoundTripper(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Status: http.StatusText(tc.status), Body: body, Header: make(http.Header)}, nil
			})}
			req, _ := http.NewRequest(http.MethodGet, "https://example.invalid/", nil)
			_, err := (setupProtocol{client: client}).send(req)
			if (err != nil) != tc.wantErr || !body.closed {
				t.Fatalf("err=%v closed=%v", err, body.closed)
			}
		})
	}
}

func TestSetupProtocolSendsDynamicUserAgent(t *testing.T) {
	var seenUAs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUAs = append(seenUAs, r.Header.Get("User-Agent"))
		key := setupCertificateKey
		if r.Method == http.MethodPost {
			key = setupBufferKey
		}
		raw, err := plist.Marshal(map[string]any{key: []byte("ok-bytes")}, plist.XMLFormat)
		if err != nil {
			t.Fatalf("marshal plist: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	wantUA := ResolveUserAgent("", "14.7.1")
	proto := setupProtocol{client: srv.Client(), userAgent: wantUA}

	cert, err := proto.certificate(context.Background(), srv.URL+"/cert")
	if err != nil || string(cert) != "ok-bytes" {
		t.Fatalf("certificate failed: %q err=%v", string(cert), err)
	}
	buf, err := proto.exchange(context.Background(), srv.URL+"/setup", []byte("req"))
	if err != nil || string(buf) != "ok-bytes" {
		t.Fatalf("exchange failed: %q err=%v", string(buf), err)
	}
	if len(seenUAs) != 2 || seenUAs[0] != wantUA || seenUAs[1] != wantUA {
		t.Fatalf("unexpected UAs=%v want=%q", seenUAs, wantUA)
	}
}

func TestAppleRootCertPoolNonNil(t *testing.T) {
	pool := AppleRootCertPool()
	if pool == nil {
		t.Fatal("AppleRootCertPool returned nil")
	}
}
