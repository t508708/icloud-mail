package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

func (s *Store) SaveAppleDeviceListSnapshot(ctx context.Context, snapshot domain.AppleDeviceListSnapshot, appleID string, revision int64) error {
	if snapshot.SyncedAt.IsZero() {
		return errors.New("device snapshot requires a sync time")
	}
	devices := append([]domain.TrustedDeviceSnapshotItem{}, snapshot.Devices...)
	for i := range devices {
		suffix := []rune(strings.TrimSpace(devices[i].SerialSuffix))
		if len(suffix) > 4 {
			devices[i].SerialSuffix = string(suffix[len(suffix)-4:])
		} else {
			devices[i].SerialSuffix = string(suffix)
		}
	}
	payload, err := json.Marshal(devices)
	if err != nil {
		return err
	}
	return s.nativeWriteTx(ctx, snapshot.AccountID, appleID, &revision, func(tx *sql.Tx) error {
		_, err := s.txExecContext(ctx, tx, `INSERT INTO apple_device_list_snapshots
			(account_id,devices_json,current_device_visible,devices_synced_at) VALUES(?,?,?,?)
			ON CONFLICT(account_id) DO UPDATE SET devices_json=excluded.devices_json,
			current_device_visible=excluded.current_device_visible,devices_synced_at=excluded.devices_synced_at`,
			snapshot.AccountID, string(payload), snapshot.CurrentDeviceVisible, timestamp(snapshot.SyncedAt))
		return err
	})
}

func (s *Store) GetAppleDeviceListSnapshot(ctx context.Context, accountID int64) (domain.AppleDeviceListSnapshot, error) {
	snapshot := domain.AppleDeviceListSnapshot{AccountID: accountID, Devices: []domain.TrustedDeviceSnapshotItem{}}
	var payload string
	var syncedAt int64
	err := s.queryRowContext(ctx, `SELECT devices_json,current_device_visible,devices_synced_at
		FROM apple_device_list_snapshots WHERE account_id=?`, accountID).
		Scan(&payload, &snapshot.CurrentDeviceVisible, &syncedAt)
	if err != nil {
		return snapshot, err
	}
	if err := json.Unmarshal([]byte(payload), &snapshot.Devices); err != nil {
		return domain.AppleDeviceListSnapshot{}, errors.New("invalid device list snapshot")
	}
	if snapshot.Devices == nil {
		snapshot.Devices = []domain.TrustedDeviceSnapshotItem{}
	}
	snapshot.SyncedAt = timeFromTimestamp(syncedAt)
	return snapshot, nil
}
