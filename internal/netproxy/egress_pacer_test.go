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

func TestWithoutManualEgressStripsExemption(t *testing.T) {
	if ManualEgress(WithoutManualEgress(nil)) {
		t.Fatal("WithoutManualEgress(nil) must return non-manual context")
	}
	manualCtx := WithManualEgress(context.Background())
	if !ManualEgress(manualCtx) {
		t.Fatal("WithManualEgress must mark context as manual")
	}
	stripped := WithoutManualEgress(manualCtx)
	if ManualEgress(stripped) {
		t.Fatal("WithoutManualEgress must strip inherited manual exemption")
	}

	deferredErr := context.DeadlineExceeded
	bgWithManual := WithBackgroundManagement(manualCtx, deferredErr)
	if got := BackgroundManagementDeferred(bgWithManual); got != nil {
		t.Fatalf("manual context should bypass background deferral, got %v", got)
	}
	bgStripped := WithoutManualEgress(bgWithManual)
	if got := BackgroundManagementDeferred(bgStripped); got != deferredErr {
		t.Fatalf("stripped context must preserve background deferral, got %v want %v", got, deferredErr)
	}

	var p EgressPacer
	now := time.Now()
	gap := 2 * time.Second
	first, retry := p.TryStart(context.Background(), "direct", now, gap, false)
	if first == nil || retry != 0 {
		t.Fatalf("initial admission failed: retry=%v", retry)
	}
	if release, wait := p.TryStart(manualCtx, "direct", now.Add(time.Second), gap, false); release == nil || wait != 0 {
		t.Fatalf("manual context should bypass pacer, got release=%v wait=%v", release != nil, wait)
	} else {
		release()
	}
	if release, wait := p.TryStart(stripped, "direct", now.Add(time.Second), gap, false); release != nil || wait != time.Second {
		t.Fatalf("stripped context must be paced by remaining gap, got release=%v wait=%v", release != nil, wait)
	}
}
