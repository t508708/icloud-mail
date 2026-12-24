package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) migrateSystemDefaultProxyConfig(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS system_default_proxy_config (
		id SMALLINT PRIMARY KEY CHECK (id = 1),
		enabled BOOLEAN NOT NULL DEFAULT FALSE,
		endpoint_ciphertext TEXT NOT NULL DEFAULT '',
		upstream_ciphertext TEXT NOT NULL DEFAULT '',
		revision BIGINT NOT NULL DEFAULT 1,
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at BIGINT NOT NULL DEFAULT 0
	)`)
	if err != nil {
		return fmt.Errorf("create system_default_proxy_config: %w", err)
	}
	return nil
}

// GetSystemDefaultProxyConfig loads the singleton global default proxy row.
// When no record exists yet, it returns the zero value and a nil error.
func (s *Store) GetSystemDefaultProxyConfig(ctx context.Context) (domain.SystemDefaultProxyConfig, error) {
	if s == nil || s.db == nil {
		return domain.SystemDefaultProxyConfig{}, errors.New("store is unavailable")
	}
	var cfg domain.SystemDefaultProxyConfig
	var updatedAt int64
	err := s.queryRowContext(ctx, `SELECT enabled, endpoint_ciphertext, upstream_ciphertext, revision, updated_by, updated_at
		FROM system_default_proxy_config WHERE id = 1`).
		Scan(&cfg.Enabled, &cfg.EndpointCiphertext, &cfg.UpstreamCiphertext, &cfg.Revision, &cfg.UpdatedBy, &updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.SystemDefaultProxyConfig{}, nil
		}
		return domain.SystemDefaultProxyConfig{}, fmt.Errorf("load system default proxy config: %w", err)
	}
	if updatedAt > 0 {
		cfg.UpdatedAt = time.Unix(0, updatedAt).UTC()
	}
	return cfg, nil
}

// SaveSystemDefaultProxyConfig validates, upgrades legacy v1 ciphertexts, checks
// key policy, and upserts the singleton global default proxy row (id = 1).
func (s *Store) SaveSystemDefaultProxyConfig(ctx context.Context, cfg domain.SystemDefaultProxyConfig) (domain.SystemDefaultProxyConfig, error) {
	if s == nil || s.db == nil {
		return domain.SystemDefaultProxyConfig{}, errors.New("store is unavailable")
	}
	if cfg.Enabled && cfg.EndpointCiphertext == "" {
		return domain.SystemDefaultProxyConfig{}, ErrInvalidAccountProxy
	}
	endpointCT, _, err := s.upgradeSystemProxyValueV1("endpoint", cfg.EndpointCiphertext)
	if err != nil {
		return domain.SystemDefaultProxyConfig{}, err
	}
	upstreamCT, _, err := s.upgradeSystemProxyValueV1("upstream", cfg.UpstreamCiphertext)
	if err != nil {
		return domain.SystemDefaultProxyConfig{}, err
	}
	cfg.EndpointCiphertext = endpointCT
	cfg.UpstreamCiphertext = upstreamCT
	cfg.UpdatedBy = strings.TrimSpace(cfg.UpdatedBy)
	now := s.now().UTC()
	updatedAt := timestamp(now)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SystemDefaultProxyConfig{}, fmt.Errorf("begin save system default proxy config: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, cfg.EndpointCiphertext, cfg.UpstreamCiphertext); err != nil {
		return domain.SystemDefaultProxyConfig{}, err
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO system_default_proxy_config
		(id, enabled, endpoint_ciphertext, upstream_ciphertext, revision, updated_by, updated_at)
		VALUES (1, ?, ?, ?, 1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			endpoint_ciphertext = excluded.endpoint_ciphertext,
			upstream_ciphertext = excluded.upstream_ciphertext,
			revision = system_default_proxy_config.revision + 1,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		cfg.Enabled, cfg.EndpointCiphertext, cfg.UpstreamCiphertext, cfg.UpdatedBy, updatedAt)
	if err != nil {
		return domain.SystemDefaultProxyConfig{}, fmt.Errorf("save system default proxy config: %w", err)
	}
	var saved domain.SystemDefaultProxyConfig
	var savedAt int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT enabled, endpoint_ciphertext, upstream_ciphertext, revision, updated_by, updated_at
		FROM system_default_proxy_config WHERE id = 1`).
		Scan(&saved.Enabled, &saved.EndpointCiphertext, &saved.UpstreamCiphertext, &saved.Revision, &saved.UpdatedBy, &savedAt); err != nil {
		return domain.SystemDefaultProxyConfig{}, fmt.Errorf("reload system default proxy config: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.SystemDefaultProxyConfig{}, fmt.Errorf("commit save system default proxy config: %w", err)
	}
	if savedAt > 0 {
		saved.UpdatedAt = time.Unix(0, savedAt).UTC()
	}
	return saved, nil
}
