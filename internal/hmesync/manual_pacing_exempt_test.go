package hmesync

import (
	"context"
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/apple"
)

type countingPacingRepo struct {
	Repository
	throttles int
}

func (r *countingPacingRepo) RecordAccountPacingThrottle(context.Context, int64, time.Time) error {
	r.throttles++
	return nil
}

func TestObservePacing503ManualProbeNeverRecords(t *testing.T) {
	repo := &countingPacingRepo{}
	s := &Service{repo: repo, now: func() time.Time { return time.Unix(1_700_000_000, 0).UTC() }}
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		err := &apple.Error{Op: "create", Kind: apple.ErrService, StatusCode: status}
		if got := s.observePacing503(context.Background(), 1, err, true); got != error(err) {
			t.Fatalf("probe error was rewritten for status %d: %v", status, got)
		}
	}
	if repo.throttles != 0 {
		t.Fatalf("manual probe polluted automatic pacing: %d events", repo.throttles)
	}
	err := &apple.Error{Op: "create", Kind: apple.ErrService, StatusCode: http.StatusServiceUnavailable}
	_ = s.observePacing503(context.Background(), 1, err, false)
	if repo.throttles != 1 {
		t.Fatalf("automatic 503 must still teach pacing, got %d", repo.throttles)
	}
}
