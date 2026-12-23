package store

import (
	"context"
	"database/sql"
	"errors"

	"icloud-api/internal/domain"
)

func validSidecarNodeName(node string) bool {
	if len(node) == 0 || len(node) > 64 {
		return false
	}
	for _, c := range node {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// BindAccountSidecarNode publishes the first assignment without moving an existing one.
func (s *Store) BindAccountSidecarNode(ctx context.Context, account domain.Account, node string) (string, error) {
	if !validSidecarNodeName(node) {
		return "", ErrDeviceFirstInput
	}
	var selected string
	var revision int64
	if account.Proxy != nil {
		revision = account.Proxy.Revision
	}
	err := s.nativeWriteTx(ctx, account.ID, account.LoginID(), &revision, func(tx *sql.Tx) error {
		err := s.txQueryRowContext(ctx, tx, `SELECT node_name FROM account_sidecar_affinities WHERE account_id=?`, account.ID).Scan(&selected)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		_, err = s.txExecContext(ctx, tx, `INSERT INTO account_sidecar_affinities(account_id,node_name,owner_epoch,device_generation,profile_revision,updated_at)
			VALUES(?,?,0,0,0,?) ON CONFLICT(account_id) DO NOTHING`, account.ID, node, timestamp(s.now()))
		if err != nil {
			return err
		}
		return s.txQueryRowContext(ctx, tx, `SELECT node_name FROM account_sidecar_affinities WHERE account_id=?`, account.ID).Scan(&selected)
	})
	return selected, err
}

func (s *Store) migrateSidecarAffinity(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_sidecar_affinities (
	account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
	node_name TEXT NOT NULL, owner_epoch BIGINT NOT NULL, device_generation INT NOT NULL,
	profile_revision INT NOT NULL, updated_at BIGINT NOT NULL)`)
	return err
}

func (s *Store) GetAccountSidecarNode(ctx context.Context, id int64) (string, error) {
	var node string
	err := s.queryRowContext(ctx, `SELECT node_name FROM account_sidecar_affinities WHERE account_id=?`, id).Scan(&node)
	return node, err
}

// CommitAccountSidecarNode serializes routing changes with lease and profile writes.
func (s *Store) CommitAccountSidecarNode(ctx context.Context, lease AccountRuntimeLease, generation DeviceGeneration, node string) error {
	return s.commitAccountSidecarNode(ctx, lease, generation, "", node)
}

func (s *Store) CommitAccountSidecarNodeFrom(ctx context.Context, lease AccountRuntimeLease, generation DeviceGeneration, previous, node string) error {
	if !validSidecarNodeName(previous) {
		return ErrDeviceFirstInput
	}
	return s.commitAccountSidecarNode(ctx, lease, generation, previous, node)
}

func (s *Store) commitAccountSidecarNode(ctx context.Context, lease AccountRuntimeLease, generation DeviceGeneration, previous, node string) error {
	if !validSidecarNodeName(node) || generation.AccountID != lease.AccountID {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	if previous != "" {
		var current string
		if err := s.txQueryRowContext(ctx, tx, `SELECT node_name FROM account_sidecar_affinities WHERE account_id=?`, lease.AccountID).Scan(&current); err != nil {
			return err
		}
		if current != previous {
			return ErrDeviceFirstConflict
		}
	}
	var current int
	var bundle string
	if err = s.txQueryRowContext(ctx, tx, `SELECT profile_revision,encrypted_bundle FROM device_generations WHERE account_id=? AND id=? AND generation_no=? AND status='active'`, lease.AccountID, generation.ID, generation.GenerationNo).Scan(&current, &bundle); err != nil {
		return err
	}
	if current != generation.ProfileRevision || bundle != generation.EncryptedBundle {
		return ErrDeviceFirstConflict
	}
	var latest int
	if err = s.txQueryRowContext(ctx, tx, `SELECT MAX(generation_no) FROM device_generations WHERE account_id=?`, lease.AccountID).Scan(&latest); err != nil {
		return err
	}
	if latest != generation.GenerationNo {
		return ErrDeviceFirstConflict
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO account_sidecar_affinities(account_id,node_name,owner_epoch,device_generation,profile_revision,updated_at) VALUES(?,?,?,?,?,?)
	ON CONFLICT(account_id) DO UPDATE SET node_name=excluded.node_name,owner_epoch=excluded.owner_epoch,device_generation=excluded.device_generation,profile_revision=excluded.profile_revision,updated_at=excluded.updated_at`, lease.AccountID, node, lease.OwnerEpoch, generation.GenerationNo, generation.ProfileRevision, timestamp(s.now()))
	if err != nil {
		return err
	}
	return tx.Commit()
}
