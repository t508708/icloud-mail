package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRC19_FamilyQuotaDecouplingAndStorageHealthParser(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// 1. familyQuotaState.isCurrent 仅校验 NativeVersion，不被 StoreVersion 变化作废
	q := familyQuotaState{
		storedRevision:  1,
		currentRevision: 1,
		nativeVersion:   plusSnapshotVersion("native-cipher-v1", "authenticated"),
		nativeCipher:    "native-cipher-v1",
		nativeStatus:    "authenticated",
		storeVersion:    plusSnapshotVersion("old-store-cipher", "authenticated"),
		storeCipher:     "new-store-cipher",
		storeStatus:     "authenticated",
		compact:         `{"storage":{"available":true,"over_quota":true,"total_bytes":53687091200,"used_bytes":53687091200,"available_bytes":0}}`,
	}
	if !q.isCurrent() {
		t.Fatal("familyQuotaState.isCurrent must remain valid when only store cipher changes")
	}

	// NativeVersion 失配时必须作废
	qBad := q
	qBad.nativeCipher = "rotated-native-cipher"
	if qBad.isCurrent() {
		t.Fatal("familyQuotaState.isCurrent must reject native version mismatch")
	}

	// 2. storageHealthFromSnapshot 正确识别超额/满配与正常空间
	fullHealth, ok := storageHealthFromSnapshot(q.compact, now)
	if !ok || !fullHealth.Known || !fullHealth.Full || !fullHealth.OverQuota || fullHealth.TotalBytes != 53687091200 {
		t.Fatalf("unexpected full health: ok=%v %+v", ok, fullHealth)
	}
	normalHealth, ok := storageHealthFromSnapshot(`{"storage":{"available":true,"over_quota":false,"total_bytes":53687091200,"used_bytes":10737418240,"available_bytes":42949672960}}`, now)
	if !ok || !normalHealth.Known || normalHealth.Full {
		t.Fatalf("unexpected normal health: ok=%v %+v", ok, normalHealth)
	}
}

func TestRC19_SaveApplePlusSnapshotPreservesCurrentStoreSubscription(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	oldStorageTime := now.Add(-20 * time.Minute)
	nativeCipher := "native-c-1"
	storeCipher := "store-c-1"
	storeVer := plusSnapshotVersion(storeCipher, "authenticated")
	existingJSON := `{"storage":{"available":true,"total_bytes":5368709120,"used_bytes":100,"available_bytes":5368709020},"plans":{"current_bytes":5368709120,"currency":"USD","items":[{"id":"50gb","bytes":53687091200,"price_display":"$0.99"}]},"subscription":{"checked":true,"present":true,"plan_name":"iCloud+ 50GB"}}`

	var savedStoreVer string
	var savedJSON string
	s := newStubStore(&stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FOR UPDATE"):
				return &stubRows{cols: []string{"version"}, data: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(q, "FROM accounts a LEFT JOIN account_mailbox_settings"):
				return &stubRows{cols: []string{"email", "apple_login_id", "mailbox_type", "revision"}, data: [][]driver.Value{{"u1@icloud.com", "u1@icloud.com", "icloud", int64(0)}}}, nil
			case strings.Contains(q, "SELECT generation,apple_id,proxy_revision,native_version,snapshot_json,store_version,observed_at FROM apple_plus_snapshots"):
				return &stubRows{
					cols: []string{"generation", "apple_id", "proxy_revision", "native_version", "snapshot_json", "store_version", "observed_at"},
					data: [][]driver.Value{{int64(3), "u1@icloud.com", int64(0), plusSnapshotVersion(nativeCipher, "authenticated"), existingJSON, storeVer, timestamp(oldStorageTime)}},
				}, nil
			case strings.Contains(q, "SELECT session_ciphertext FROM apple_native_sessions"):
				return &stubRows{cols: []string{"session_ciphertext"}, data: [][]driver.Value{{nativeCipher}}}, nil
			case strings.Contains(q, "SELECT encrypted_payload,status FROM apple_store_sessions"):
				return &stubRows{cols: []string{"encrypted_payload", "status"}, data: [][]driver.Value{{storeCipher, "authenticated"}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO apple_plus_snapshots") {
				savedStoreVer, _ = args[4].Value.(string)
				savedJSON, _ = args[5].Value.(string)
			}
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()

	// StoreVersion=="" 但试图写 subscription 状态必须被拒绝
	err := s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		NativeVersion: plusSnapshotVersion(nativeCipher, "authenticated"),
		StoreVersion:  "",
		Generation:    3,
		JSON:          `{"storage":{"available":true},"subscription":{"checked":true,"present":true}}`,
		ObservedAt:    now,
	}, nativeCipher, "")
	if err == nil {
		t.Fatal("expected unversioned snapshot with subscription state to be rejected")
	}

	// StoreVersion=="" 且仅更新 storage 时，必须保留库内有效的当前 Store 订阅和 StoreVersion
	err = s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		NativeVersion: plusSnapshotVersion(nativeCipher, "authenticated"),
		StoreVersion:  "",
		Generation:    3,
		JSON:          `{"storage":{"available":true,"over_quota":true,"total_bytes":53687091200,"used_bytes":53687091200,"available_bytes":0}}`,
		ObservedAt:    now,
	}, nativeCipher, "")
	if err != nil {
		t.Fatalf("SaveApplePlusSnapshot merge failed: %v", err)
	}
	if savedStoreVer != storeVer {
		t.Fatalf("expected preserved store_version %q, got %q", storeVer, savedStoreVer)
	}
	var merged map[string]any
	if err := json.Unmarshal([]byte(savedJSON), &merged); err != nil {
		t.Fatalf("unmarshal saved json: %v", err)
	}
	if !strings.Contains(savedJSON, `"iCloud+ 50GB"`) || !strings.Contains(savedJSON, `"over_quota":true`) {
		t.Fatalf("expected merged storage+subscription json, got %s", savedJSON)
	}

	// Store 并发续期导致 incoming StoreVersion 失配，但携带有效实时容量时，必须剥离旧订阅并保留实时容量
	savedStoreVer = ""
	savedJSON = ""
	err = s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		NativeVersion: plusSnapshotVersion(nativeCipher, "authenticated"),
		StoreVersion:  plusSnapshotVersion("stale-store-cipher", "authenticated"),
		Generation:    3,
		JSON:          `{"storage":{"available":true,"over_quota":true,"total_bytes":53687091200,"used_bytes":53687091200,"available_bytes":0},"subscription":{"checked":true,"present":true,"plan_name":"StalePlan"}}`,
		ObservedAt:    now,
	}, nativeCipher, "stale-store-cipher")
	if err != nil {
		t.Fatalf("SaveApplePlusSnapshot with concurrent store rotation must still preserve live storage: %v", err)
	}
	if savedStoreVer != storeVer {
		t.Fatalf("expected preserved current store_version %q, got %q", storeVer, savedStoreVer)
	}
	if strings.Contains(savedJSON, `"StalePlan"`) || !strings.Contains(savedJSON, `"iCloud+ 50GB"`) || !strings.Contains(savedJSON, `"over_quota":true`) {
		t.Fatalf("expected stale subscription stripped and current subscription+live storage preserved, got %s", savedJSON)
	}

	// JIT 后续刷新订阅成功但容量接口短暂失败（storage.available=false，且真实 StoragePlans 含 current_bytes/currency 与空 items）时：
	// 1. 同账号/同代理/同 NativeVersion 必须保留已有实时容量与已有有效报价 plans
	// 2. 必须继承原容量观测时间 oldStorageTime，而非被新订阅的 now 覆盖
	savedStoreVer = ""
	savedJSON = ""
	err = s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		ProxyRevision: 0,
		NativeVersion: plusSnapshotVersion(nativeCipher, "authenticated"),
		StoreVersion:  storeVer,
		Generation:    3,
		JSON:          `{"storage":{"available":false},"plans":{"current_bytes":0,"currency":"USD","items":[]},"subscription":{"checked":true,"present":true,"plan_name":"iCloud+ 200GB"}}`,
		ObservedAt:    now,
	}, nativeCipher, storeCipher)
	if err != nil {
		t.Fatalf("SaveApplePlusSnapshot subscription-only merge failed: %v", err)
	}
	if savedStoreVer != storeVer {
		t.Fatalf("expected store_version %q, got %q", storeVer, savedStoreVer)
	}
	if !strings.Contains(savedJSON, `"iCloud+ 200GB"`) || !strings.Contains(savedJSON, `"total_bytes":5368709120`) || !strings.Contains(savedJSON, `"available":true`) {
		t.Fatalf("expected existing live storage preserved alongside new subscription, got %s", savedJSON)
	}
	if !strings.Contains(savedJSON, `"price_display":"$0.99"`) {
		t.Fatalf("expected existing non-empty plans preserved when incoming StoragePlans has current_bytes/currency and empty items, got %s", savedJSON)
	}
	parsedHealth, ok := storageHealthFromSnapshot(savedJSON, now)
	if !ok || !parsedHealth.ObservedAt.Equal(oldStorageTime) {
		t.Fatalf("carried-over storage must keep original observedAt %v, got ok=%v observedAt=%v json=%s", oldStorageTime, ok, parsedHealth.ObservedAt, savedJSON)
	}

	// FetchStorageInfo 成功（storage.available=true）但 FetchPlanInfo 短暂失败返回空 items 时，
	// 同 NativeVersion 下仍须保留已有有效报价，且 storage_observed_at 更新为本次新观测时间 now
	savedJSON = ""
	err = s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		ProxyRevision: 0,
		NativeVersion: plusSnapshotVersion(nativeCipher, "authenticated"),
		StoreVersion:  storeVer,
		Generation:    3,
		JSON:          `{"storage":{"available":true,"total_bytes":5368709120,"used_bytes":2048,"available_bytes":5368707072},"plans":{"current_bytes":5368709120,"currency":"USD","items":[]},"subscription":{"checked":true,"present":true,"plan_name":"iCloud+ 200GB"}}`,
		ObservedAt:    now,
	}, nativeCipher, storeCipher)
	if err != nil {
		t.Fatalf("SaveApplePlusSnapshot live-storage with empty plans failed: %v", err)
	}
	if !strings.Contains(savedJSON, `"price_display":"$0.99"`) {
		t.Fatalf("expected existing non-empty plans preserved even when FetchStorageInfo succeeded, got %s", savedJSON)
	}
	if !strings.Contains(savedJSON, `"used_bytes":2048`) {
		t.Fatalf("expected fresh live storage preserved, got %s", savedJSON)
	}
	parsedFreshHealth, ok := storageHealthFromSnapshot(savedJSON, oldStorageTime)
	if !ok || !parsedFreshHealth.ObservedAt.Equal(now) {
		t.Fatalf("fresh live storage must update storage_observed_at to %v, got ok=%v observedAt=%v json=%s", now, ok, parsedFreshHealth.ObservedAt, savedJSON)
	}

	// NativeVersion 变更时不得跨版本继承旧容量与旧报价
	savedJSON = ""
	err = s.SaveApplePlusSnapshot(context.Background(), ApplePlusSnapshot{
		AccountID:     1,
		AppleID:       "u1@icloud.com",
		ProxyRevision: 0,
		NativeVersion: plusSnapshotVersion(nativeCipher, "expired"),
		StoreVersion:  storeVer,
		Generation:    3,
		JSON:          `{"storage":{"available":false},"subscription":{"checked":true,"present":true,"plan_name":"iCloud+ 200GB"}}`,
		ObservedAt:    now,
	}, nativeCipher, storeCipher)
	if err != nil {
		t.Fatalf("SaveApplePlusSnapshot with changed native version failed: %v", err)
	}
	if strings.Contains(savedJSON, `"total_bytes":5368709120`) || strings.Contains(savedJSON, `"available":true`) {
		t.Fatalf("must not carry over stale storage across NativeVersion change, got %s", savedJSON)
	}
}

func TestRC19_GetAccountStorageHealthSharedPoolAndBatchAutoLogin(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	orgNative := "org-native-1"
	orgCompact := `{"storage":{"available":true,"over_quota":true,"total_bytes":53687091200,"used_bytes":53687091200,"available_bytes":0}}`

	var batchQueryCount int
	var batchArgCount int
	s := newStubStore(&stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "WHERE a.id="):
				// 子号自身无快照（列顺序：compact, nativeVer, storeVer, storedRev, curRev, nativeCipher, nativeStatus, storeCipher, storeStatus, observedTS）
				return &stubRows{
					cols: []string{"compact", "nv", "sv", "sr", "cr", "nc", "ns", "sc", "ss", "obs"},
					data: [][]driver.Value{{"", "", "", int64(0), int64(0), "", "", "", "", int64(0)}},
				}, nil
			case strings.Contains(q, "FROM apple_family_snapshots WHERE account_id="):
				return &stubRows{
					cols: []string{"member", "organizer", "storage_known", "storage_participating", "storage_enabled", "members_json"},
					data: [][]driver.Value{{true, false, true, true, true, `[{"apple_id":"org@icloud.com","organizer":true}]`}},
				}, nil
			case strings.Contains(q, "FROM apple_family_storage_sources"):
				return &stubRows{}, nil
			case strings.Contains(q, "JOIN apple_family_snapshots afs"):
				return &stubRows{
					cols: []string{"compact", "nv", "sv", "sr", "cr", "nc", "ns", "sc", "ss", "obs"},
					data: [][]driver.Value{{
						orgCompact,
						plusSnapshotVersion(orgNative, "authenticated"),
						"",
						int64(0), int64(0),
						orgNative, "authenticated",
						"", "",
						timestamp(now),
					}},
				}, nil
			case strings.Contains(q, "FROM account_auto_login_configs WHERE account_id IN"):
				batchQueryCount++
				batchArgCount += len(args)
				return &stubRows{
					cols: []string{"account_id", "enabled", "region", "code_source", "credentials_ciphertext", "revision", "created_at", "updated_at"},
					data: [][]driver.Value{
						{int64(10), false, "global", "trusted_device_local", "ct-10", int64(1), timestamp(now), timestamp(now)},
						{int64(20), true, "global", "trusted_device_local", "ct-20", int64(2), timestamp(now), timestamp(now)},
					},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}, now)
	defer s.db.Close()

	health, err := s.GetAccountStorageHealth(context.Background(), 20)
	if err != nil {
		t.Fatalf("GetAccountStorageHealth: %v", err)
	}
	if !health.Known || !health.Full || !health.SharedPool || health.TotalBytes != 53687091200 {
		t.Fatalf("expected shared pool full health from organizer, got %+v", health)
	}

	// 验证去重 + 过滤非正 ID + 超过 400 自动分块
	ids := make([]int64, 0, 410)
	ids = append(ids, 0, -5, 10, 20, 10)
	for i := int64(100); i < 502; i++ {
		ids = append(ids, i)
	}
	batch, err := s.ListAccountAutoLoginConfigsByIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("ListAccountAutoLoginConfigsByIDs: %v", err)
	}
	if batchQueryCount != 2 || batchArgCount != 404 {
		t.Fatalf("expected 2 chunked queries covering 404 unique positive IDs, got queries=%d args=%d", batchQueryCount, batchArgCount)
	}
	if batch[10].CredentialsCiphertext != "ct-10" || batch[20].CredentialsCiphertext != "ct-20" {
		t.Fatalf("unexpected batch configs: %+v", batch)
	}
}
