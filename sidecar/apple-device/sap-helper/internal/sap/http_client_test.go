package sap

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPClientRejectsInvalidProxy(t *testing.T) {
	for _, raw := range []string{
		"http://", "://broken", "http://127.0.0.1", "http://127.0.0.1:0",
		"http://127.0.0.1:65536", "http://127.0.0.1:no", "ftp://127.0.0.1:21",
		"http://127.0.0.1:80/path", "http://127.0.0.1:80?", "http://127.0.0.1:80#x",
	} {
		t.Run(raw, func(t *testing.T) {
			client, err := NewHTTPClient(raw, time.Second, nil)
			if err == nil || client != nil {
				t.Fatalf("invalid proxy accepted: client=%v err=%v", client, err)
			}
		})
	}
}

func TestHTTPClientRouteIsolation(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	var transports []*http.Transport
	for _, marker := range []string{"route-a", "route-b"} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, marker)
		}))
		t.Cleanup(proxy.Close)
		client, err := NewHTTPClient(proxy.URL, time.Second, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.CloseIdleConnections)
		tr := client.Transport.(*http.Transport)
		transports = append(transports, tr)
		if tr.DialContext == nil || tr.TLSHandshakeTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 ||
			tr.IdleConnTimeout <= 0 || tr.MaxConnsPerHost <= 0 || tr.MaxResponseHeaderBytes <= 0 {
			t.Fatal("missing transport resource limits")
		}
		resp, err := client.Get("http://remote-name.invalid/path")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != marker {
			t.Fatalf("route response=%q err=%v", body, err)
		}
	}
	if transports[0] == transports[1] || transports[0].TLSClientConfig == transports[1].TLSClientConfig {
		t.Fatal("routes share transport state")
	}
	direct, err := NewHTTPClient("", time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.CloseIdleConnections()
	if direct.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("direct route inherited an environment proxy")
	}
}

func TestHTTPClientSOCKSCancellationBoundsHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			_, err = io.Copy(io.Discard, conn)
		}
		done <- err
	}()
	client, err := NewHTTPClient("socks5h://"+ln.Addr().String(), time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://remote-name.invalid/", nil)
	if resp, err := client.Do(req); err == nil {
		resp.Body.Close()
		t.Fatal("stalled SOCKS handshake succeeded")
	}
	select {
	case err := <-done:
		if err != nil && !strings.Contains(err.Error(), "closed") {
			t.Fatalf("proxy connection exceeded handshake timeout: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proxy connection remained open after cancellation")
	}
}
