package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/store"
)

func TestReleaseActiveCounterDeletesZeroEntries(t *testing.T) {
	hosts := map[string]int{"hooks.a.test": 2, "hooks.b.test": 1}
	releaseActiveCounter(hosts, "hooks.a.test")
	if hosts["hooks.a.test"] != 1 {
		t.Fatalf("expected count=1 after first decrement, got %d", hosts["hooks.a.test"])
	}
	releaseActiveCounter(hosts, "hooks.a.test")
	releaseActiveCounter(hosts, "hooks.b.test")
	releaseActiveCounter(hosts, "nonexistent.test")
	if len(hosts) != 0 {
		t.Fatalf("expected all zero-count keys deleted to prevent map leak, got %v", hosts)
	}
}

type batchProcessRepo struct {
	batch     []store.PoolWebhookPayloadSource
	claimed   atomic.Bool
	completed atomic.Int32
}

func (r *batchProcessRepo) ClaimDueWebhookDeliveries(_ context.Context, _ int) ([]store.PoolWebhookPayloadSource, error) {
	if r.claimed.Swap(true) {
		return nil, nil
	}
	return append([]store.PoolWebhookPayloadSource(nil), r.batch...), nil
}
func (r *batchProcessRepo) VerifyWebhookStillAuthorized(context.Context, store.PoolWebhookDelivery) (bool, string, error) {
	return true, "", nil
}
func (r *batchProcessRepo) CancelWebhookDelivery(context.Context, int64, string, string) error {
	return nil
}
func (r *batchProcessRepo) CompleteWebhookDelivery(_ context.Context, _ int64, _ string, delivered bool, _ int, _ string, _ time.Duration, _ int) error {
	if delivered {
		r.completed.Add(1)
	}
	return nil
}

func TestDispatcherProcessOnceDrainsMultipleHostsAndClients(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	repo := &batchProcessRepo{
		batch: []store.PoolWebhookPayloadSource{
			{Delivery: store.PoolWebhookDelivery{ID: 1, EventID: "e1", ClientID: "c1", EventType: "webhook.test", WebhookURL: srv.URL, ClaimToken: "t1"}, EventTime: time.Now()},
			{Delivery: store.PoolWebhookDelivery{ID: 2, EventID: "e2", ClientID: "c2", EventType: "webhook.test", WebhookURL: srv.URL, ClaimToken: "t2"}, EventTime: time.Now()},
		},
	}
	d := NewDispatcher(repo, Config{AllowInsecureTest: true, PollInterval: time.Hour})
	defer d.Stop()
	d.ProcessOnce(context.Background())
	if repo.completed.Load() != 2 {
		t.Fatalf("completed = %d, want 2", repo.completed.Load())
	}
}
