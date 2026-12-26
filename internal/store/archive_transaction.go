package store

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
)

// Publication callers pass the underlying *sql.Tx to shared write helpers.
// Only active publications own a pending set, discarded on rollback.
var activeArchivePublications sync.Map // *sql.Tx -> *archivePublicationTx

type archivePublicationTx struct {
	Tx               *sql.Tx
	store            *Store
	aliases          map[int64]struct{}
	lockedAccounts   map[int64]struct{}
	addedBytes       int64
	webhooksEnqueued bool
}

func recordArchiveAccountLock(tx *sql.Tx, accountID int64) {
	if active, ok := activeArchivePublications.Load(tx); ok {
		active.(*archivePublicationTx).lockedAccounts[accountID] = struct{}{}
	}
}

func (s *Store) beginArchivePublication(ctx context.Context, addressNamespace bool) (*archivePublicationTx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if addressNamespace {
		if err := s.lockAddressNamespaceTx(ctx, tx); err != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("lock archive address namespace: %w", err)
		}
	}
	p := &archivePublicationTx{
		Tx: tx, store: s,
		aliases:        make(map[int64]struct{}),
		lockedAccounts: make(map[int64]struct{}),
	}
	activeArchivePublications.Store(tx, p)
	return p, nil
}

func (p *archivePublicationTx) Commit() error {
	activeArchivePublications.Delete(p.Tx)
	if err := p.Tx.Commit(); err != nil {
		return err
	}
	for id := range p.aliases {
		p.store.invalidateAliasCache(id)
	}
	if p.webhooksEnqueued {
		p.store.NotifyWebhookDeliveries()
	}
	return nil
}

func (p *archivePublicationTx) Rollback() error {
	activeArchivePublications.Delete(p.Tx)
	return p.Tx.Rollback()
}
