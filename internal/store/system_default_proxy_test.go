package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

func TestSystemDefaultProxyMigrationAndCRUD(t *testing.T) {
	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x31}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	var execSQL []string
	var savedEndpoint, savedUpstream, savedBy string
	var savedEnabled bool
	var savedRev int64
	var savedAt int64
	hasRow := false

	conn := &stubConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			execSQL = append(execSQL, query)
			if strings.Contains(query, "INSERT INTO system_default_proxy_config") {
				savedEnabled = args[0].Value.(bool)
				savedEndpoint = args[1].Value.(string)
				savedUpstream = args[2].Value.(string)
				savedBy = args[3].Value.(string)
				savedAt = args[4].Value.(int64)
				if hasRow {
					savedRev++
				} else {
					savedRev = 1
					hasRow = true
				}
			}
			return driver.RowsAffected(1), nil
		},
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "FROM system_default_proxy_config WHERE id = 1") {
				if !hasRow {
					return &stubRows{cols: []string{"enabled", "endpoint_ciphertext", "upstream_ciphertext", "revision", "updated_by", "updated_at"}}, nil
				}
				return &stubRows{
					cols: []string{"enabled", "endpoint_ciphertext", "upstream_ciphertext", "revision", "updated_by", "updated_at"},
					data: [][]driver.Value{{savedEnabled, savedEndpoint, savedUpstream, savedRev, savedBy, savedAt}},
				}, nil
			}
			return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
		},
	}
	db := sql.OpenDB(stubConnector{conn: conn})
	defer db.Close()
	s := &Store{db: db, now: func() time.Time { return now }, rowCipher: cipher}

	// Migration creates singleton table with CHECK (id = 1).
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.migrateSystemDefaultProxyConfig(context.Background(), tx); err != nil {
		t.Fatalf("migrateSystemDefaultProxyConfig: %v", err)
	}
	_ = tx.Commit()
	if len(execSQL) == 0 || !strings.Contains(execSQL[0], "system_default_proxy_config") || !strings.Contains(execSQL[0], "CHECK (id = 1)") {
		t.Fatalf("unexpected migration SQL: %v", execSQL)
	}

	// Empty table returns zero value + nil error.
	empty, err := s.GetSystemDefaultProxyConfig(context.Background())
	if err != nil || empty.Enabled || empty.EndpointCiphertext != "" || empty.Revision != 0 {
		t.Fatalf("expected zero value with nil err, got (%+v, %v)", empty, err)
	}

	// Enabled without endpoint fails validation.
	if _, err := s.SaveSystemDefaultProxyConfig(context.Background(), domain.SystemDefaultProxyConfig{Enabled: true}); !errors.Is(err, ErrInvalidAccountProxy) {
		t.Fatalf("expected ErrInvalidAccountProxy, got %v", err)
	}

	// Legacy v1 ciphertext upgrades to spc2 on save.
	v1Endpoint, err := cipher.Encrypt("http://u:p@proxy.example.com:8080")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.SaveSystemDefaultProxyConfig(context.Background(), domain.SystemDefaultProxyConfig{
		Enabled:            true,
		EndpointCiphertext: v1Endpoint,
		UpdatedBy:          " admin ",
	})
	if err != nil {
		t.Fatalf("SaveSystemDefaultProxyConfig: %v", err)
	}
	if !strings.HasPrefix(saved.EndpointCiphertext, "spc2.") || saved.Revision != 1 || saved.UpdatedBy != "admin" || !saved.UpdatedAt.Equal(now) {
		t.Fatalf("unexpected saved record: %+v", saved)
	}
	plain, err := cipher.DecryptSystemProxyValue("endpoint", saved.EndpointCiphertext)
	if err != nil || plain != "http://u:p@proxy.example.com:8080" {
		t.Fatalf("decrypted endpoint mismatch: (%q, %v)", plain, err)
	}
}

func TestSystemDefaultProxyRotationInventoryAndValidation(t *testing.T) {
	// Inventory targets and domain labels.
	foundEP, foundUP := false, false
	for _, target := range ciphertextInventoryTargets {
		if target.name == "system_default_proxy_config:endpoint" && target.versionHint == "spc2" {
			foundEP = true
		}
		if target.name == "system_default_proxy_config:upstream" && target.versionHint == "spc2" {
			foundUP = true
		}
	}
	if !foundEP || !foundUP {
		t.Fatalf("missing system_default_proxy_config entries in ciphertextInventoryTargets")
	}
	epID, epLabel := CiphertextTargetDomain("system_default_proxy_config:endpoint")
	upID, upLabel := CiphertextTargetDomain("system_default_proxy_config:upstream")
	if epID != "system_default_proxy_endpoint" || epLabel != "全局默认落地代理凭据" {
		t.Fatalf("unexpected endpoint domain: (%q, %q)", epID, epLabel)
	}
	if upID != "system_default_proxy_upstream" || upLabel != "全局默认前置代理凭据" {
		t.Fatalf("unexpected upstream domain: (%q, %q)", upID, upLabel)
	}

	// Rotation targets and table specs.
	if !slices.Contains(EncryptedRotationTargets, "system_default_proxy_config:endpoint") ||
		!slices.Contains(EncryptedRotationTargets, "system_default_proxy_config:upstream") {
		t.Fatalf("missing system_default_proxy_config entries in EncryptedRotationTargets")
	}
	for _, name := range []string{"system_default_proxy_config:endpoint", "system_default_proxy_config:upstream"} {
		spec, ok := encryptedRotationTables[name]
		if !ok || spec.pkColumn != "id" || !spec.pkIsInt || spec.modernVersion != "spc2" || spec.legacyVersion != "v1" || spec.joinsAccount {
			t.Fatalf("unexpected rotation spec for %s: %+v (ok=%v)", name, spec, ok)
		}
	}

	// List, CAS update, Rewrap, activity inspection, and master key validation.
	k1 := bytes.Repeat([]byte{0x11}, 32)
	k2 := bytes.Repeat([]byte{0x22}, 32)
	c1, err := secure.NewCipher(k1)
	if err != nil {
		t.Fatal(err)
	}
	ring, err := secure.NewKeyRingCipher(map[string][]byte{secure.PrimaryKeyID: k1, "k2": k2}, "k2")
	if err != nil {
		t.Fatal(err)
	}
	wrongCipher, err := secure.NewCipher(k2)
	if err != nil {
		t.Fatal(err)
	}

	epCT, err := c1.EncryptSystemProxyValue("endpoint", "http://alice:pw@proxy.example.com:8080")
	if err != nil {
		t.Fatal(err)
	}
	upCT, err := c1.EncryptSystemProxyValue("upstream", "socks5://relay.example.com:1080")
	if err != nil {
		t.Fatal(err)
	}

	var updatedSQL string
	var updatedArgs []driver.NamedValue
	conn := &stubConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			updatedSQL = query
			updatedArgs = args
			return driver.RowsAffected(1), nil
		},
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "to_regclass("):
				if len(args) > 0 {
					if tbl, ok := args[0].Value.(string); ok && tbl == "system_default_proxy_config" {
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
					}
				}
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(query, "SELECT endpoint_ciphertext, upstream_ciphertext FROM system_default_proxy_config"):
				return &stubRows{cols: []string{"endpoint_ciphertext", "upstream_ciphertext"}, data: [][]driver.Value{{epCT, upCT}}}, nil
			case strings.Contains(query, "SELECT id, endpoint_ciphertext FROM system_default_proxy_config"):
				return &stubRows{cols: []string{"id", "endpoint_ciphertext"}, data: [][]driver.Value{{int64(1), epCT}}}, nil
			case strings.Contains(query, "SELECT COUNT(*) FROM system_default_proxy_config"):
				if !strings.Contains(query, "t.enabled=TRUE") || strings.Contains(query, "account_id") {
					t.Fatalf("unexpected activity query: %s", query)
				}
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
			default:
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			}
		},
	}
	db := sql.OpenDB(stubConnector{conn: conn})
	defer db.Close()
	s := &Store{db: db, now: time.Now}

	rows, err := s.ListEncryptedRotationRows(context.Background(), "system_default_proxy_config:endpoint", "", 10)
	if err != nil || len(rows) != 1 || rows[0].RowID != "1" || rows[0].Ciphertext != epCT {
		t.Fatalf("unexpected ListEncryptedRotationRows result: (%+v, %v)", rows, err)
	}
	rewrapped, err := RewrapEncryptedRotationRow(ring, rows[0])
	if err != nil || !strings.HasPrefix(rewrapped, "spc2.k2.") {
		t.Fatalf("unexpected RewrapEncryptedRotationRow result: (%q, %v)", rewrapped, err)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.compareAndSwapEncryptedRotationRowTx(context.Background(), tx, rows[0], rewrapped); err != nil {
		t.Fatalf("compareAndSwapEncryptedRotationRowTx: %v", err)
	}
	if !strings.Contains(updatedSQL, "UPDATE system_default_proxy_config SET endpoint_ciphertext=$1 WHERE id=$2 AND endpoint_ciphertext=$3") || len(updatedArgs) != 3 {
		t.Fatalf("unexpected CAS update: sql=%q args=%v", updatedSQL, updatedArgs)
	}
	if err := s.validateExtendedStoredCiphertexts(context.Background(), tx, c1); err != nil {
		t.Fatalf("expected valid ciphertext check to pass, got %v", err)
	}
	if err := s.validateExtendedStoredCiphertexts(context.Background(), tx, wrongCipher); err == nil {
		t.Fatal("expected wrong master key to fail system_default_proxy_config validation")
	}
	summary := CiphertextTargetSummary{NonEmptyRows: 1}
	target := ciphertextInventoryTarget{name: "system_default_proxy_config:endpoint", table: "system_default_proxy_config", column: "endpoint_ciphertext"}
	if err := s.inspectCiphertextActivityTx(context.Background(), tx, target, time.Now().UnixNano(), &summary); err != nil {
		t.Fatalf("inspectCiphertextActivityTx: %v", err)
	}
	if summary.ActiveRows != 1 || summary.InactiveRows != 0 {
		t.Fatalf("unexpected activity summary: %+v", summary)
	}
	_ = tx.Rollback()
}
