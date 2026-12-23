package webhook

import (
	"context"
	"icloud-api/internal/store"
	"time"
)

type deliveryJournal interface {
	PrepareWebhookDelivery(context.Context, store.PoolWebhookDelivery, []byte) ([]byte, error)
	RecordWebhookDuration(context.Context, store.PoolWebhookDelivery, time.Duration) error
}
