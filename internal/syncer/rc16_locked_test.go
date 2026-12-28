package syncer

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/apple"
)

type rc16Guard struct {
	recorded []int64
}

func (*rc16Guard) IsAccountLocked(_ context.Context, id int64) bool { return id == 91 }
func (g *rc16Guard) RecordAccountLocked(_ context.Context, id int64, _ error) {
	g.recorded = append(g.recorded, id)
}

func TestRC16LockedSync(t *testing.T) {
	ctx := context.Background()
	m := &Manager{}
	guard := &rc16Guard{}
	m.SetAccountLockGuard(guard)
	if err := m.SyncAccount(ctx, 91); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatal(err)
	}
	if err := m.syncWebMailSelfHealProbeLocked(ctx, 91); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatal(err)
	}
	active, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &ActiveReceiver{manager: m, ctx: ctx, workers: map[int64]*activeReceiverWorker{91: {ctx: active, cancel: cancel}}}
	r.ArmAccount(91, time.Minute)
	if !r.workers[91].armedUntil.IsZero() {
		t.Fatal("armed locked receiver")
	}
	m.SetAccountEvictionHook(r.CancelAccount)
	work, done := m.trackAccountWork(ctx, 91)
	defer done()
	other, release := m.trackAccountWork(ctx, 92)
	defer release()
	m.EvictLockedAccount(91)
	if active.Err() == nil || work.Err() == nil || other.Err() != nil {
		t.Fatal("eviction not scoped to locked account")
	}
	m.reportLocked(ctx, 92, errors.Join(apple.ErrAccountLocked, context.Canceled))
	if len(guard.recorded) != 1 || guard.recorded[0] != 92 {
		t.Fatalf("missing lock report: %v", guard.recorded)
	}
	// Shared receiver attribution: once reported for owner #93, outer member #94 must not be mis-locked.
	wrapped := m.reportLockedForAccount(ctx, 93, apple.ErrAccountLocked)
	m.reportLocked(ctx, 94, wrapped)
	if len(guard.recorded) != 2 || guard.recorded[1] != 93 {
		t.Fatalf("shared receiver misattributed lock: %v", guard.recorded)
	}
}
