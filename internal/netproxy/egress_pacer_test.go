package netproxy

import (
	"context"
	"testing"
	"time"
)

func TestEgressPacerSharedAdmission(t *testing.T) {
	var p EgressPacer
	ctx := context.Background()
	now := time.Now()
	gap := 1500 * time.Millisecond
	first, retry := p.TryStart(ctx, "direct", now, gap, true)
	if first == nil || retry != 0 {
		t.Fatal("first renewal was not admitted")
	}
	if release, wait := p.TryStart(ctx, "direct", now.Add(time.Second), time.Second, false); release != nil || wait != 500*time.Millisecond {
		t.Fatalf("creation did not respect renewal spacing: %v", wait)
	}
	second, _ := p.TryStart(ctx, "direct", now.Add(gap), 4*time.Second, true)
	if second == nil {
		t.Fatal("second renewal was not admitted")
	}
	ready := now.Add(gap + 4*time.Second)
	if release, wait := p.TryStart(ctx, "direct", ready, gap, true); release != nil || wait <= 0 {
		t.Fatal("third renewal exceeded two slots")
	}
	if release, _ := p.TryStart(ctx, "other", now, gap, true); release == nil {
		t.Fatal("independent route blocked")
	} else {
		release()
	}
	if release, _ := p.TryStart(WithManualEgress(ctx), "direct", now, gap, true); release == nil {
		t.Fatal("manual request blocked")
	} else {
		release()
	}
	first()
	first()
	third, _ := p.TryStart(ctx, "direct", ready, gap, true)
	if third == nil {
		t.Fatal("admission delay consumed before slot acquisition")
	}
	if release, wait := p.TryStart(ctx, "direct", ready, time.Second, false); release != nil || wait != gap {
		t.Fatalf("spacing did not begin at admission: %v", wait)
	}
	second()
	third()
}

func TestEgressRouteKeyExcludesCredentials(t *testing.T) {
	a, err := EgressRouteKey(Config{Endpoint: "http://alice:pass@proxy.local:8080"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := EgressRouteKey(Config{Endpoint: "http://bob:other@proxy.local:8080"})
	if err != nil || a != b || a != "http://proxy.local:8080" {
		t.Fatalf("route keys: %q %q %v", a, b, err)
	}
}
