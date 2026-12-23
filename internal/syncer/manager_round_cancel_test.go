package syncer

import (
	"context"
	"testing"
	"time"
)

func TestRoundStartCanceledWork(t *testing.T) {
	work, cancel := context.WithCancel(t.Context())
	cancel()
	for _, delay := range []time.Duration{0, time.Second} {
		if waitRoundStartJitter(t.Context(), work, nil, delay) {
			t.Fatalf("started canceled work with delay %s", delay)
		}
	}
}
