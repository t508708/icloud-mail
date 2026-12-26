package autologincode

import (
	"net/http"
	"testing"

	"icloud-api/internal/netproxy"
)

func TestProxyTransportPoolIsolatesReusesEvictsAndCloses(t *testing.T) {
	client := NewClient()
	client.proxyPoolLimit = 2

	proxyA := netproxy.Config{Endpoint: "http://proxy-a.example.com:8080"}
	proxyAUpstream := netproxy.Config{Endpoint: "http://proxy-a.example.com:8080", Upstream: "socks5://up-a.example.com:1080"}
	proxyB := netproxy.Config{Endpoint: "http://proxy-b.example.com:8080"}
	proxyC := netproxy.Config{Endpoint: "http://proxy-c.example.com:8080"}

	cA1 := client.proxyHTTPClient(proxyA)
	cA2 := client.proxyHTTPClient(proxyA)
	if cA1 != cA2 {
		t.Fatal("expected identical proxy config to reuse pooled http.Client")
	}
	trA, ok := cA1.Transport.(*http.Transport)
	if !ok || trA.DisableKeepAlives {
		t.Fatalf("expected Keep-Alive enabled on pooled proxy transport, got %#v", cA1.Transport)
	}

	// Different upstream must be isolated into a distinct transport entry.
	cAU := client.proxyHTTPClient(proxyAUpstream)
	if cAU == cA1 {
		t.Fatal("expected distinct upstream proxy to use an isolated http.Client")
	}

	// Pool capacity is 2: currently [proxyAUpstream (MRU), proxyA (LRU)].
	// Touch proxyA so proxyAUpstream becomes LRU, then insert proxyB -> evicts proxyAUpstream.
	if got := client.proxyHTTPClient(proxyA); got != cA1 {
		t.Fatal("expected proxyA to remain pooled before eviction")
	}
	cB := client.proxyHTTPClient(proxyB)
	if cB == cA1 {
		t.Fatal("expected distinct proxyB http.Client")
	}

	client.proxyPoolMu.Lock()
	_, hasA := client.proxyPool[proxyTransportKey(proxyA)]
	_, hasAU := client.proxyPool[proxyTransportKey(proxyAUpstream)]
	_, hasB := client.proxyPool[proxyTransportKey(proxyB)]
	poolLen := len(client.proxyPool)
	lruLen := client.proxyLRU.Len()
	client.proxyPoolMu.Unlock()
	if poolLen != 2 || lruLen != 2 || !hasA || hasAU || !hasB {
		t.Fatalf("unexpected LRU state after eviction: len=%d/%d hasA=%v hasAU=%v hasB=%v", poolLen, lruLen, hasA, hasAU, hasB)
	}

	// Insert proxyC -> evicts proxyA (now LRU).
	_ = client.proxyHTTPClient(proxyC)
	client.proxyPoolMu.Lock()
	_, hasA = client.proxyPool[proxyTransportKey(proxyA)]
	_, hasC := client.proxyPool[proxyTransportKey(proxyC)]
	client.proxyPoolMu.Unlock()
	if hasA || !hasC {
		t.Fatalf("expected proxyA evicted and proxyC present: hasA=%v hasC=%v", hasA, hasC)
	}

	// Close clears all entries cleanly.
	client.Close()
	client.proxyPoolMu.Lock()
	afterCloseMap := len(client.proxyPool)
	afterCloseLRU := client.proxyLRU.Len()
	client.proxyPoolMu.Unlock()
	if afterCloseMap != 0 || afterCloseLRU != 0 {
		t.Fatalf("expected empty proxy pool after Close(), got map=%d lru=%d", afterCloseMap, afterCloseLRU)
	}
}
