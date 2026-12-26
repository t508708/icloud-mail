package syncer

import (
	"context"
	"slices"
	"testing"

	"icloud-api/internal/domain"
)

type batchEvictionFetcher struct {
	MailFetcher
	calls []int64
}

func (f *batchEvictionFetcher) EvictAccountConnection(id int64) {
	f.calls = append(f.calls, id)
}

type batchEvictionRepo struct{ Repository }

func (batchEvictionRepo) GetAccount(context.Context, int64) (domain.Account, error) {
	return domain.Account{}, context.Canceled
}

func (batchEvictionRepo) ListMailReceivers(context.Context) ([]domain.MailReceiver, error) {
	id := int64(7)
	return []domain.MailReceiver{
		{ID: 8, Shared: true, OwnerAccountID: &id},
		{ID: 9, Shared: true, OwnerAccountID: &id},
		{ID: 10, OwnerAccountID: &id},
	}, nil
}

func TestEvictAccountConnectionWithReceivers(t *testing.T) {
	f := &batchEvictionFetcher{}
	m := &Manager{repo: batchEvictionRepo{}, fetcher: f, accountEvictionHook: func(id int64) {
		if id != 7 || !slices.Equal(f.calls, []int64{7}) {
			t.Fatalf("hook(%d) after %v", id, f.calls)
		}
		f.calls = append(f.calls, 0)
	}}
	m.EvictAccountConnectionWithReceivers(7, []int64{5, -2, 0, 5, 8})
	if !slices.Equal(f.calls, []int64{7, 0, -5, -8, -9}) {
		t.Fatal(f.calls)
	}
}
