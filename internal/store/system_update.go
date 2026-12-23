package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type SystemUpdateConfig struct {
	RemoteURL string `json:"remote_url"`
}

func (s *Store) migrateSystemSettings(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS system_settings (
		setting_key TEXT PRIMARY KEY,
		value_json TEXT NOT NULL,
		updated_by BIGINT NOT NULL DEFAULT 0,
		updated_at TIMESTAMPTZ NOT NULL
	)`)
	return err
}

func (s *Store) GetSystemUpdateConfig(ctx context.Context) (SystemUpdateConfig, error) {
	var cfg SystemUpdateConfig
	var raw string
	err := s.queryRowContext(ctx, `SELECT value_json FROM system_settings WHERE setting_key='system_update'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg, err
}

func (s *Store) SaveSystemUpdateConfig(ctx context.Context, cfg SystemUpdateConfig, adminID int64) error {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	_, err = s.execContext(ctx, `INSERT INTO system_settings(setting_key,value_json,updated_by,updated_at)
		VALUES('system_update',?,?,CURRENT_TIMESTAMP)
		ON CONFLICT(setting_key) DO UPDATE SET value_json=excluded.value_json,
		updated_by=excluded.updated_by,updated_at=excluded.updated_at`, string(raw), adminID)
	return err
}
