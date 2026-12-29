package httpserver

import (
	"testing"
	"time"
)

func TestNextWaitMailboxChangeCapsRetryDelay(t *testing.T) {
	ch1 := make(chan struct{})
	ch2 := make(chan struct{})
	close(ch1)

	srv := &Server{}
	srv.SetMailboxChanges(func(accountID int64) (<-chan struct{}, time.Duration) {
		if accountID == 1 {
			return ch1, 45 * time.Second
		}
		return ch2, 3 * time.Second
	})

	gotCh, gotDelay := srv.nextWaitMailboxChange(1, ch1)
	if gotCh != nil {
		t.Fatal("expected already-closed channel to be suppressed")
	}
	if gotDelay != waitDemandRetryCap {
		t.Fatalf("capped delay = %v, want %v", gotDelay, waitDemandRetryCap)
	}

	gotCh, gotDelay = srv.nextWaitMailboxChange(2, ch1)
	if gotCh != ch2 {
		t.Fatal("expected active channel ch2")
	}
	if gotDelay != 3*time.Second {
		t.Fatalf("uncapped short delay = %v, want 3s", gotDelay)
	}
}
