package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"time"
)

var ErrPublicationDraining = errors.New("credential publication is draining")

const MaxPublishLeases = 4096

func (s *Store) migratePublishCoordination(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS credential_publish_lock (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO credential_publish_lock(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS credential_publication_generation (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO credential_publication_generation(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS credential_publish_drains (scope TEXT PRIMARY KEY, token TEXT NOT NULL, expires_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS credential_publish_leases (token TEXT NOT NULL, scope TEXT NOT NULL, expires_at BIGINT NOT NULL, PRIMARY KEY(token,scope))`,
		`CREATE INDEX IF NOT EXISTS credential_publish_lease_scope ON credential_publish_leases(scope,expires_at)`,
		`CREATE TABLE IF NOT EXISTS pool_binding_sequence (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO pool_binding_sequence(id,revision) VALUES(1,1) ON CONFLICT(id) DO NOTHING`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return err
		}
	}
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE pool_project_aliases ADD COLUMN IF NOT EXISTS binding_revision BIGINT NOT NULL DEFAULT 1`)
	return err
}

func publicationToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

const credPublishGlobalKey = 7301944805

// Older callers that cannot name their affected aliases take the exclusive gate.
func (s *Store) lockCredentialPublishTx(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock($1::bigint)`, credPublishGlobalKey)
	return err
}

// Every publisher takes the gate before its sorted scopes. Client/admin readers
// can overlap, while a drain takes the exclusive side of the same scope.
func (s *Store) lockPublishScopesTx(ctx context.Context, tx *sql.Tx, scopes []string, drain bool) error {
	if slices.Contains(scopes, "*") {
		return s.lockCredentialPublishTx(ctx, tx)
	}
	_, err := s.txExecContext(ctx, tx, `WITH gate AS MATERIALIZED (
		SELECT pg_advisory_xact_lock_shared($1::bigint)
	), keys AS MATERIALIZED (
		SELECT DISTINCT CASE WHEN scope ~ '^alias:[0-9]+$'
			THEN -substring(scope FROM 7)::bigint
			ELSE (hashtextextended(scope, 17) & 4611686018427387903) | 4611686018427387904 END AS k
		FROM unnest($2::text[]) AS t(scope)
	)
	SELECT CASE WHEN k<0 OR $3::boolean THEN pg_advisory_xact_lock(k)
		ELSE pg_advisory_xact_lock_shared(k) END
	FROM gate CROSS JOIN keys ORDER BY k`, credPublishGlobalKey, scopes, drain)
	return err
}

// AcquirePublishLease registers before callers re-read authorization. A drain
// cannot commit new credentials until this lease ends, including that re-read.
func (s *Store) AcquirePublishLease(ctx context.Context, scopes []string, deadline time.Time) (string, error) {
	if len(scopes) == 0 || !deadline.After(time.Now()) {
		return "", ErrPublicationDraining
	}
	token, err := publicationToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = s.lockPublishScopesTx(ctx, tx, scopes, false); err != nil {
		return "", err
	}
	now := time.Now()
	if !deadline.After(now) {
		return "", ErrPublicationDraining
	}
	res, err := s.txExecContext(ctx, tx, `WITH expired AS (
		DELETE FROM credential_publish_leases WHERE (token,scope) IN (
			SELECT token,scope FROM credential_publish_leases WHERE expires_at<=$1
			ORDER BY token,scope FOR UPDATE SKIP LOCKED
		)
	)
	INSERT INTO credential_publish_leases(token,scope,expires_at)
	SELECT DISTINCT $2::text, sc, $3::bigint FROM unnest($4::text[]) AS t(sc)
	WHERE NOT EXISTS (SELECT 1 FROM credential_publish_drains
		WHERE expires_at>$1 AND (scope='*' OR scope=ANY($4) OR '*'=ANY($4)))
	AND (SELECT count(DISTINCT token) FROM credential_publish_leases WHERE expires_at>$1)<$5`,
		now.UnixNano(), token, deadline.UnixNano(), scopes, MaxPublishLeases)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 || !deadline.After(time.Now()) {
		return "", ErrPublicationDraining
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) ReleasePublishLease(ctx context.Context, token string) error {
	_, err := s.execContext(ctx, `DELETE FROM credential_publish_leases WHERE token=?`, token)
	return err
}

func (s *Store) BeginPublicationDrain(ctx context.Context, scope string, deadline time.Time) (string, error) {
	token, err := publicationToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = s.lockPublishScopesTx(ctx, tx, []string{scope}, true); err != nil {
		return "", err
	}
	now := time.Now().UnixNano()
	if deadline.UnixNano() <= now {
		return "", ErrPublicationDraining
	}
	if _, err = s.txExecContext(ctx, tx, `DELETE FROM credential_publish_drains WHERE expires_at<=? AND scope=?`, now, scope); err != nil {
		return "", err
	}
	var overlap bool
	if scope == "*" {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>?)`, now).Scan(&overlap)
	} else {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>? AND scope IN ('*', ?))`, now, scope).Scan(&overlap)
	}
	if err != nil {
		return "", err
	}
	if overlap {
		return "", ErrPublicationDraining
	}
	if scope == "*" {
		if _, err = s.txExecContext(ctx, tx, `UPDATE credential_publication_generation SET revision=revision+1 WHERE id=1`); err != nil {
			return "", err
		}
	}
	if _, err = s.txExecContext(ctx, tx, `INSERT INTO credential_publish_drains(scope,token,expires_at) VALUES(?,?,?)`, scope, token, deadline.UnixNano()); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Store) PublicationGeneration(ctx context.Context) (int64, error) {
	var revision int64
	err := s.queryRowContext(ctx, `SELECT revision FROM credential_publication_generation WHERE id=1`).Scan(&revision)
	return revision, err
}

func (s *Store) WaitPublicationDrain(ctx context.Context, scope string) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pending bool
		var err error
		if scope == "*" {
			err = s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>?)`, time.Now().UnixNano()).Scan(&pending)
		} else {
			err = s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>? AND scope IN ('*', ?))`, time.Now().UnixNano(), scope).Scan(&pending)
		}
		if err != nil {
			return err
		}
		if !pending {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Store) EndPublicationDrain(ctx context.Context, token string) error {
	_, err := s.execContext(ctx, `DELETE FROM credential_publish_drains WHERE token=?`, token)
	return err
}

// PoolProjectPublicationIdentity includes the persistent link generation and
// project key, so unlink/relink and key changes invalidate a waiting response.
func (s *Store) PoolProjectPublicationIdentity(ctx context.Context, clientID string, aliasID int64) (string, int64, error) {
	var key string
	var revision int64
	err := s.queryRowContext(ctx, `SELECT c.token_hash,COALESCE(p.binding_revision,0) FROM pool_clients c LEFT JOIN pool_project_aliases p ON p.client_id=c.id AND p.alias_id=? WHERE c.id=? AND c.enabled=TRUE`, aliasID, clientID).Scan(&key, &revision)
	return key, revision, err
}
