package applefamily

import (
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"icloud-api/internal/apple"
)

func TestEgressBreakerKeepsSharedCircuitWhenAdmittingAccount(t *testing.T) {
	now := time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})
	identity := EgressIdentity{AccountID: 1}
	key := identity.Fingerprint()
	shared := &egressCircuit{lastSeen: now.Add(-time.Minute)}
	b.circuits[key] = shared
	for i := 1; i < maxTrackedEgressCircuits; i++ {
		b.circuits["other:"+strconv.Itoa(i)] = &egressCircuit{lastSeen: now.Add(time.Second)}
	}

	permit, err := b.Begin(identity)
	if err != nil {
		t.Fatal(err)
	}
	if b.circuits[key] != shared || len(b.circuits) != maxTrackedEgressCircuits {
		t.Fatalf("slot admission lost the shared circuit or exceeded capacity: %d circuits", len(b.circuits))
	}
	b.Observe(permit, &net.OpError{Op: "dial", Err: errors.New("transport failure")})
	if !b.IsOpen(EgressIdentity{AccountID: 2}) {
		t.Fatal("transport failure did not open the shared circuit")
	}
	before := b.circuits[egressAccountKey(key, 2)]
	if _, err := b.Begin(EgressIdentity{AccountID: 2}); !errors.Is(err, ErrEgressOpen) {
		t.Fatalf("Begin while shared breaker is open: %v", err)
	}
	if before != nil || b.circuits[egressAccountKey(key, 2)] != nil || len(b.circuits) != maxTrackedEgressCircuits {
		t.Fatal("a blocked request allocated an account circuit")
	}
}

func TestEgressBreakerCapacityPreservesOpenCircuitsAndProbe(t *testing.T) {
	now := time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{})
	for i := range maxTrackedEgressCircuits - 1 {
		b.circuits["other:"+strconv.Itoa(i)] = &egressCircuit{lastSeen: now, until: now.Add(time.Minute)}
	}
	direct := EgressIdentity{}
	key := direct.Fingerprint()
	b.circuits[key] = &egressCircuit{lastSeen: now.Add(-time.Hour), until: now.Add(-time.Second)}
	probe, err := b.Begin(direct)
	if err != nil || !probe.probe {
		t.Fatalf("expected a half-open probe: %v", err)
	}

	unknown := EgressIdentity{Endpoint: "new"}
	if _, err := b.Begin(unknown); !errors.Is(err, ErrEgressOpen) {
		t.Fatalf("Begin with no free slot: %v", err)
	}
	if !b.IsOpen(direct) || len(b.circuits) != maxTrackedEgressCircuits {
		t.Fatal("capacity pressure removed an open circuit or probe")
	}
	b.Observe(probe, nil)
	if _, err := b.Begin(unknown); err != nil {
		t.Fatalf("Begin after a slot became evictable: %v", err)
	}
}

func TestEgressBreakerCapacityKeepsScopedRateLimit(t *testing.T) {
	now := time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC)
	b := NewEgressBreakerWithOptions(func() time.Time { return now }, EgressBreakerOptions{FailureThreshold: 1})
	for i := range maxTrackedEgressCircuits - 1 {
		b.circuits["other:"+strconv.Itoa(i)] = &egressCircuit{lastSeen: now, until: now.Add(time.Minute)}
	}
	identity := EgressIdentity{AccountID: 1}
	key := identity.Fingerprint()
	shared := &egressCircuit{lastSeen: now}
	b.circuits[key] = shared

	b.RecordRiskEvent(identity, apple.ErrRateLimited)
	if b.IsOpen(identity) || len(shared.failures) != 0 || len(shared.rateEvents) != 1 {
		t.Fatal("a single account's throttling switched to unscoped shared failure accounting")
	}
}

func TestEgressBreakerResetAllClearsSubthresholdFailures(t *testing.T) {
	b := NewEgressBreakerWithOptions(time.Now, EgressBreakerOptions{FailureThreshold: 2})
	direct := EgressIdentity{}
	for i := range 2 {
		permit, err := b.Begin(direct)
		if err != nil {
			t.Fatal(err)
		}
		b.Observe(permit, &net.OpError{Op: "dial", Err: errors.New("transport failure")})
		if i == 0 {
			if n := b.ResetAll(); n != 1 {
				t.Fatalf("ResetAll cleared %d circuits, want 1", n)
			}
		}
	}
	if b.IsOpen(direct) {
		t.Fatal("failure before reset counted toward the next trip")
	}
}
