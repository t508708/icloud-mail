package apple

import (
	"context"
	"net/http"
	"testing"

	"icloud-api/internal/netproxy"
)

func TestRequestTransportUsesDefaultEgressUnlessCustomOrExplicit(t *testing.T) {
	prev := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetDefaultEgress(prev)
		netproxy.SetDefaultPolicy(prevPolicy)
	})
	netproxy.SetDefaultPolicy(netproxy.Policy{BlockPrivate: false})
	netproxy.SetDefaultEgress(netproxy.Config{
		Endpoint: "http://host.docker.internal:17902",
	})

	client, err := NewClient(Config{})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// Default client without context proxy should build a cached proxy transport using DefaultEgress.
	rt, err := client.requestTransport(WithAccount(context.Background(), 42))
	if err != nil {
		t.Fatalf("requestTransport fallback: %v", err)
	}
	if rt == client.transport {
		t.Fatal("expected requestTransport to use fallback proxy transport rather than direct transport")
	}

	// Explicit context proxy should produce a distinct transport from the fallback.
	explicitRT, err := client.requestTransport(WithAccountProxy(context.Background(), 42, netproxy.Config{
		Endpoint: "socks5://203.0.113.88:1080",
	}))
	if err != nil {
		t.Fatalf("requestTransport explicit: %v", err)
	}
	if explicitRT == rt || explicitRT == client.transport {
		t.Fatal("expected explicit per-account proxy to override fallback proxy transport")
	}

	// Custom injected transport (used by unit tests/mocks) must not be hijacked by DefaultEgress.
	called := false
	stubRT := roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: http.StatusOK}, nil
	})
	customClient, err := NewClient(Config{Transport: stubRT})
	if err != nil {
		t.Fatalf("NewClient custom: %v", err)
	}
	gotCustom, err := customClient.requestTransport(context.Background())
	if err != nil {
		t.Fatalf("requestTransport custom: %v", err)
	}
	if gotCustom == nil {
		t.Fatal("expected custom transport to be returned")
	}
	if _, err := gotCustom.RoundTrip(&http.Request{}); err != nil {
		t.Fatalf("custom RoundTrip failed: %v", err)
	}
	if !called {
		t.Fatal("expected custom transport to bypass DefaultEgress and invoke stub")
	}
}
