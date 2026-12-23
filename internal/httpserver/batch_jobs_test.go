package httpserver

import (
	"testing"
	"time"
)

func TestBatchItemTimeoutFitsInsideClaimLease(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want time.Duration
	}{
		{"account_sync", 30 * time.Second},
		{"account_doctor", 2 * time.Minute},
		{"alias_delete", 3 * time.Minute},
		{"alias_create", 5 * time.Minute},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			got := batchItemTimeout(tc.kind)
			if got != tc.want || got >= 15*time.Minute {
				t.Fatalf("timeout=%s want=%s, must finish before lease expiry", got, tc.want)
			}
		})
	}
}
