package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

func rotationFixture(t *testing.T, name string, cipher *secure.Cipher, checkpoint bool) EncryptedRotationRow {
	t.Helper()
	r := EncryptedRotationRow{Table: name, RowID: "7", EntityID: 7, AccountID: 7,
		LoginID: "owner@example.com", LoginSnapshot: "owner@example.com", DSIDSnapshot: "123",
		Generation: 2, Status: "authenticated", KeyID: secure.PrimaryKeyID,
		OrganizerAccountID: 7, TargetAccountID: 8, OwnerAdminID: 9, TargetEmailHash: strings.Repeat("a", 64)}
	var err error
	switch name {
	case "apple_native_devices":
		r.Ciphertext, err = cipher.EncryptNativeDevice(7, domain.NativeDeviceSecrets{IdentifierB64: "device", SerialNumber: "serial"}, r.LoginID)
	case "apple_native_sessions":
		value := domain.NativeSessionSecrets{AppleID: r.LoginID, ADSID: "adsid", DSID: "123", MMEAuthToken: "token"}
		if checkpoint {
			r.Status = "expired"
			r.Ciphertext, err = cipher.EncryptNativeRootCheckpoint(7, value, r.LoginID)
		} else {
			r.Ciphertext, err = cipher.EncryptNativeSession(7, value, r.LoginID)
		}
	case "apple_aps_devices":
		r.Ciphertext, err = cipher.EncryptAppleAPS(7, secure.AppleAPSSecrets{CertificatePEM: "certificate", PrivateKeyPEM: "key"})
	case "apple_store_sessions":
		r.Ciphertext, err = cipher.EncryptAppleStoreSession(7, domain.AppleStoreSecrets{DSID: "123", PasswordToken: "token"}, r.LoginID)
	case "device_generations":
		r.RowID, r.EntityID = "generation", 0
		r.Ciphertext, err = cipher.EncryptDeviceGeneration(7, 2, []byte("bundle"), r.LoginID)
	case "accounts":
		r.Ciphertext, err = cipher.EncryptAccountPassword(7, "password")
	case "mail_receivers":
		r.Ciphertext, err = cipher.EncryptReceiverPassword(7, "password")
	case "account_proxy_configs:endpoint", "account_proxy_configs:upstream":
		_, field, _ := strings.Cut(name, ":")
		r.Ciphertext, err = cipher.EncryptAccountProxyValue(7, field, "https://proxy.example")
	case "system_default_proxy_config:endpoint", "system_default_proxy_config:upstream":
		r.RowID, r.EntityID = "1", 1
		_, field, _ := strings.Cut(name, ":")
		r.Ciphertext, err = cipher.EncryptSystemProxyValue(field, "https://proxy.example")
	case "pool_clients":
		r.RowID = "client"
		r.Ciphertext, err = cipher.EncryptWebhookSecret(r.RowID, "secret")
	case "pool_clients:token":
		r.RowID = "client"
		r.Ciphertext, err = cipher.EncryptPoolClientToken(r.RowID, "project-key")
	case "pending_alias_api_keys":
		r.Ciphertext, err = cipher.EncryptPendingAliasAPIKeyV2(7, "api-key")
	case "hme_creation_intents":
		r.RowID = "intent"
		r.Ciphertext, err = cipher.EncryptHMEIntentAPIKey(7, "api-key")
	case "aliases":
		credentials, credentialErr := secure.NewAliasCredentials()
		if credentialErr != nil {
			t.Fatal(credentialErr)
		}
		r.Ciphertext, err = cipher.EncryptAliasCredentials(7, credentials)
	case "apple_web_sessions", "apple_account_sessions", "apple_store_sessions:framework", "apple_app_passwords":
		channel := "icloud_web"
		switch name {
		case "apple_account_sessions":
			channel = "account_web"
		case "apple_store_sessions:framework":
			channel = storeFrameworkStateChannel
		case "apple_app_passwords":
			channel = appleAppPasswordChannel(r.DSIDSnapshot)
		}
		r.Ciphertext, err = cipher.EncryptAppleSessionForAccount(7, r.LoginID, channel, "payload")
	case "account_auto_login_configs":
		r.Ciphertext, err = cipher.EncryptAutoLoginCredentialsV2(7, r.LoginID, []byte("credentials"))
	case "apple_family_invitations":
		r.RowID = strings.Repeat("a", 32)
		r.Ciphertext, err = cipher.EncryptFamilyInviteCodeV2(r.RowID, 7, 8, 9, r.TargetEmailHash, "code")
	case "device_app_passwords":
		r.Ciphertext, err = cipher.EncryptAppPassword(7, "app-password")
	default:
		t.Fatalf("missing fixture for %s", name)
	}
	if err != nil {
		t.Fatalf("%s fixture: %v", name, err)
	}
	return r
}

func TestEncryptedRegistryRewrapAllTargets(t *testing.T) {
	old, err := secure.NewCipher(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	ring, err := secure.NewKeyRingCipher(map[string][]byte{secure.PrimaryKeyID: bytes.Repeat([]byte{1}, 32), "next": bytes.Repeat([]byte{2}, 32)}, "next")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range EncryptedRotationTargets {
		t.Run(name, func(t *testing.T) {
			row := rotationFixture(t, name, old, false)
			replacement, err := RewrapEncryptedRotationRow(ring, row)
			if err != nil || !strings.Contains(replacement, ".next.") {
				t.Fatalf("rewrap=%q err=%v", replacement, err)
			}
			row.Ciphertext = replacement
			if again, err := RewrapEncryptedRotationRow(ring, row); err != nil || again != "" {
				t.Fatalf("active ciphertext: replacement=%q err=%v", again, err)
			}
			row.Ciphertext = replacement[:len(replacement)-4] + "AAAA"
			if _, err := RewrapEncryptedRotationRow(ring, row); err == nil {
				t.Fatal("active ciphertext skipped authentication")
			}
		})
	}
	for _, name := range []string{"apple_native_sessions", "apple_app_passwords"} {
		t.Run(name+"_historical", func(t *testing.T) {
			row := rotationFixture(t, name, old, true)
			if name == "apple_app_passwords" {
				row.LoginSnapshot, row.DSIDSnapshot = "", ""
				row.Ciphertext, err = old.EncryptAppPassword(row.AccountID, "historical")
				if err != nil {
					t.Fatal(err)
				}
			}
			row.Ciphertext, err = RewrapEncryptedRotationRow(ring, row)
			if err != nil || row.Ciphertext == "" {
				t.Fatalf("historical rewrap: %v", err)
			}
			if again, err := RewrapEncryptedRotationRow(ring, row); err != nil || again != "" {
				t.Fatalf("historical active: replacement=%q err=%v", again, err)
			}
		})
	}
}

func TestEncryptedRegistryCASRetainsSnapshotPredicates(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range EncryptedRotationTargets {
		t.Run(name, func(t *testing.T) {
			row := rotationFixture(t, name, cipher, false)
			var query string
			var values []driver.NamedValue
			affected := int64(1)
			s := newStubStore(&stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					if strings.Contains(q, "SELECT updated_at") {
						return issueRow(int64(1)), nil
					}
					return issueRow(row.LoginID), nil
				},
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					query, values = q, args
					return driver.RowsAffected(affected), nil
				},
			}, time.Now())
			defer s.db.Close()
			if err := s.CompareAndSwapEncryptedRotationRow(context.Background(), row, ""); err != nil {
				t.Fatal(err)
			}
			if values[0].Value != row.Ciphertext || !strings.Contains(query, encryptedRotationTables[name].cipherColumn+"=$") {
				t.Fatalf("snapshot CAS: %s %v", query, values)
			}
			required := map[string][]string{
				"device_generations":             {"account_id", "generation_no", "key_id"},
				"apple_native_sessions":          {"account_id", "status"},
				"apple_store_sessions:framework": {"account_id", "apple_id"},
				"apple_app_passwords":            {"account_id", "status", "login_id_snapshot", "dsid_snapshot"},
				"apple_family_invitations":       {"organizer_account_id", "target_account_id", "owner_admin_id", "target_email_hash"},
			}
			for _, column := range required[name] {
				if !strings.Contains(query, " AND "+column+"=$") {
					t.Fatalf("missing %s: %s", column, query)
				}
			}
			if name == "aliases" && strings.Contains(query, "account_id") {
				t.Fatalf("unexpected alias account predicate: %s", query)
			}
			affected = 0
			if err := s.CompareAndSwapEncryptedRotationRow(context.Background(), row, "replacement"); !errors.Is(err, ErrKeyRotationConflict) {
				t.Fatalf("stale snapshot: %v", err)
			}
		})
	}
}
