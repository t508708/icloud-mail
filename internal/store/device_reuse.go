package store

import (
	"context"
	"encoding/json"
	"strings"

	"icloud-api/internal/domain"
)

type DeviceReuseSummary struct {
	SharedAccountCount         int
	VirtualSharedAccountCount  int
	ExternalSharedAccountCount int
	ExternalSharedDevices      []ExternalSharedDevice
	DeviceAccounts             map[string]int
}

// ExternalSharedDevice contains display metadata from the requested account only.
type ExternalSharedDevice struct {
	Name               string `json:"name"`
	ModelName          string `json:"model_name"`
	DeviceFingerprint  string `json:"device_fingerprint"`
	SharedAccountCount int    `json:"shared_account_count"`
}

// DeviceReuse compares full identifiers, never display suffixes or short fingerprints.
// A nil account scope allows all accounts; an empty scope allows none.
func (s *Store) DeviceReuse(ctx context.Context, accountID int64, scope []int64) (DeviceReuseSummary, error) {
	result := DeviceReuseSummary{DeviceAccounts: make(map[string]int), ExternalSharedDevices: []ExternalSharedDevice{}}
	allowed := make(map[int64]bool, len(scope))
	for _, id := range scope {
		allowed[id] = true
	}
	rows, err := s.queryContext(ctx, `SELECT a.id,COALESCE(n.device_id_hash,''),COALESCE(d.devices_json,'[]')
		FROM accounts a LEFT JOIN apple_native_devices n ON n.account_id=a.id
		LEFT JOIN apple_device_list_snapshots d ON d.account_id=a.id
		WHERE a.enabled=TRUE OR a.id=?`, accountID)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	type evidence struct {
		id      int64
		native  string
		devices []domain.TrustedDeviceSnapshotItem
	}
	var records []evidence
	var current evidence
	for rows.Next() {
		var item evidence
		var payload string
		if err := rows.Scan(&item.id, &item.native, &payload); err != nil {
			return result, err
		}
		if scope != nil && !allowed[item.id] {
			continue
		}
		if err := json.Unmarshal([]byte(payload), &item.devices); err != nil {
			return result, err
		}
		item.native = strings.TrimSpace(item.native)
		records = append(records, item)
		if item.id == accountID {
			current = item
			result.VirtualSharedAccountCount = 1
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	nativeCount := 0
	for _, item := range records {
		if current.native != "" && item.native == current.native {
			nativeCount++
		}
	}
	result.VirtualSharedAccountCount = max(result.VirtualSharedAccountCount, nativeCount)
	seenExternal := make(map[string]bool)
	for _, device := range current.devices {
		if !reusableDevice(device) {
			continue
		}
		count := 0
		virtualCount, externalCount := 1, 0
		for _, item := range records {
			matched, virtual, external := false, false, false
			for _, peer := range item.devices {
				if !reusableDevice(peer) {
					continue
				}
				if device.ID != "" && device.ID == peer.ID || device.IdentityFingerprint != "" && device.IdentityFingerprint == peer.IdentityFingerprint {
					matched = true
					if device.CurrentDevice || peer.CurrentDevice {
						virtual = item.id != accountID
					} else {
						external = true
					}
				}
			}
			if matched {
				count++
			}
			if virtual {
				virtualCount++
			}
			if external {
				externalCount++
			}
		}
		result.DeviceAccounts[device.ID] = max(result.DeviceAccounts[device.ID], count)
		result.VirtualSharedAccountCount = max(result.VirtualSharedAccountCount, virtualCount)
		result.SharedAccountCount = max(result.SharedAccountCount, count)
		if !device.CurrentDevice {
			result.ExternalSharedAccountCount = max(result.ExternalSharedAccountCount, externalCount)
			key := device.IdentityFingerprint
			if key == "" {
				key = device.ID
			}
			if externalCount > 1 && !seenExternal[key] {
				seenExternal[key] = true
				result.ExternalSharedDevices = append(result.ExternalSharedDevices, ExternalSharedDevice{
					Name: device.Name, ModelName: device.ModelName, DeviceFingerprint: device.DeviceFingerprint, SharedAccountCount: externalCount,
				})
			}
		}
	}
	result.SharedAccountCount = max(result.SharedAccountCount, result.VirtualSharedAccountCount)
	return result, nil
}

func reusableDevice(d domain.TrustedDeviceSnapshotItem) bool {
	return d.CurrentDevice || d.IsTrustedDevice || d.SupportsVerificationCodes
}
