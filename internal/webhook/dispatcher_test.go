package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"icloud-api/internal/store"
)

func TestValidateTargetURLRejectsLoopbackAndPrivate(t *testing.T) {
	for _, raw := range []string{"https://127.0.0.1/hook", "https://10.0.0.8/hook", "https://192.168.1.5/hook", "https://[::1]/hook"} {
		if _, err := ValidateTargetURL(raw, false); !errors.Is(err, ErrBlockedWebhookAddress) {
			t.Fatalf("%s: err=%v", raw, err)
		}
	}
	if _, err := ValidateTargetURL("https://hooks.example.invalid/hook", false); err != nil {
		t.Fatalf("public target rejected: %v", err)
	}
}

type dispatcherTestRepo struct {
	done chan struct{}
}

func (r *dispatcherTestRepo) ClaimDueWebhookDeliveries(context.Context, int) ([]store.PoolWebhookPayloadSource, error) {
	return nil, nil
}
func (r *dispatcherTestRepo) VerifyWebhookStillAuthorized(context.Context, store.PoolWebhookDelivery) (bool, string, error) {
	return true, "", nil
}
func (r *dispatcherTestRepo) CancelWebhookDelivery(context.Context, int64, string, string) error {
	return nil
}
func (r *dispatcherTestRepo) CompleteWebhookDelivery(_ context.Context, _ int64, _ string, delivered bool, status int, _ string, _ time.Duration, _ int) error {
	if delivered && status == http.StatusNoContent {
		select {
		case <-r.done:
		default:
			close(r.done)
		}
	}
	return nil
}

func TestDispatcherDeliversWebhook(t *testing.T) {
	received := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("X-ICloudMail-Event") != "webhook.ping" {
			t.Errorf("unexpected request: %s %s", r.Method, r.Header)
		}
		w.WriteHeader(http.StatusNoContent)
		close(received)
	}))
	defer server.Close()
	repo := &dispatcherTestRepo{done: make(chan struct{})}
	d := NewDispatcher(repo, Config{AllowInsecureTest: true, PollInterval: time.Hour})
	d.deliverOne(context.Background(), store.PoolWebhookPayloadSource{
		Delivery:  store.PoolWebhookDelivery{ID: 1, EventID: "evt-1", ClientID: "client", EventType: "webhook.test", WebhookURL: server.URL, ClaimToken: "claim"},
		EventTime: time.Now(),
	})
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("webhook was not delivered")
	}
}
