package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestIssue85_ProjectAndRequestOTPFilterIntersectionAndDomainStrictness(t *testing.T) {
	mustFrom := func(addrs ...domain.MailAddress) string {
		b, err := json.Marshal(addrs)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	appleMail := mustFrom(domain.MailAddress{Name: "Apple", Email: "noreply@email.apple.com"})
	spoofedDisplayName := mustFrom(domain.MailAddress{Name: "noreply@apple.com", Email: "evil@attacker.org"})
	suffixSpoof := mustFrom(domain.MailAddress{Name: "Not Apple", Email: "otp@notapple.com"})
	attackerMail := mustFrom(domain.MailAddress{Name: "Attacker", Email: "code@attacker.org"})

	// 1. ProjectSenderFilter AND SenderFilter must intersect, not union.
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", attackerMail, "[]", "[]", "Your login code",
		splitFilterTokens("apple.com"), nil,
		splitFilterTokens("attacker.org"), nil, "",
	) {
		t.Fatal("request sender=attacker.org must NOT bypass project sender_filter=apple.com")
	}

	if !messageMatchesOTPFilterGroups(
		"root@icloud.com", appleMail, "[]", "[]", "Your Apple login code",
		splitFilterTokens("apple.com"), splitFilterTokens("login"),
		splitFilterTokens("email.apple.com"), splitFilterTokens("apple"), "",
	) {
		t.Fatal("matching both project and request sender/subject filters should pass")
	}

	// 2. Request subject filter cannot widen project subject filter.
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", appleMail, "[]", "[]", "Billing invoice",
		splitFilterTokens("apple.com"), splitFilterTokens("verification"),
		nil, splitFilterTokens("invoice"), "",
	) {
		t.Fatal("request subject=invoice must NOT bypass project subject_filter=verification")
	}

	// 3. Domain-style sender token must NOT match sender.Name or fake suffix domain.
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", spoofedDisplayName, "[]", "[]", "Code",
		splitFilterTokens("apple.com"), nil, nil, nil, "",
	) {
		t.Fatal("domain filter apple.com must NOT match spoofed display name")
	}
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", suffixSpoof, "[]", "[]", "Code",
		splitFilterTokens("apple.com"), nil, nil, nil, "",
	) {
		t.Fatal("domain filter apple.com must NOT match notapple.com")
	}
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", spoofedDisplayName, "[]", "[]", "Code",
		splitFilterTokens("@apple.com"), nil, nil, nil, "",
	) {
		t.Fatal("domain filter @apple.com must NOT match spoofed display name")
	}
	// Exact email address rule must only match sender.Email strictly.
	if messageMatchesOTPFilterGroups(
		"root@icloud.com", spoofedDisplayName, "[]", "[]", "Code",
		splitFilterTokens("noreply@apple.com"), nil, nil, nil, "",
	) {
		t.Fatal("exact email filter must NOT match sender.Name")
	}
	// Plain keyword still matches display name or email.
	if !messageMatchesOTPFilterGroups(
		"root@icloud.com", appleMail, "[]", "[]", "Code",
		splitFilterTokens("apple"), nil, nil, nil, "",
	) {
		t.Fatal("plain keyword filter should match legitimate sender")
	}
}

func TestIssue85_HMESenderFiltersUseRestoredAddressWithoutTrustingSpoofedName(t *testing.T) {
	for _, sender := range []domain.MailAddress{
		{Email: "noreply_at_tm_openai_com_s82z54a7sr6w1c_c5tc4323@icloud.com", DisplayEmail: "noreply@tm.openai.com"},
		{Email: "noreply_at_tm_openai_com_s82z54a7sr6w1c_c5tc4323@icloud.com"},
	} {
		for _, token := range []string{"openai.com", "tm.openai.com", "noreply@tm.openai.com"} {
			if !sendersMatchTokens([]domain.MailAddress{sender}, []string{token}) {
				t.Fatalf("HME sender=%+v token=%q should match", sender, token)
			}
		}
	}

	for _, token := range []string{"openai.com", "@openai.com", "noreply@openai.com"} {
		if sendersMatchTokens([]domain.MailAddress{{
			Email:        "evil@attacker.org",
			Name:         "openai.com",
			DisplayEmail: "noreply@openai.com",
		}}, []string{token}) {
			t.Fatalf("non-HME sender must not match spoofed token=%q", token)
		}
	}
	if sendersMatchTokens([]domain.MailAddress{{Email: "otp@notopenai.com"}}, []string{"openai.com"}) {
		t.Fatal("fake domain suffix must not match openai.com")
	}
}

func TestIssue86_EvictionUpdatesDBBeforeRemovingDiskFile(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	t.Run("db_update_failure_preserves_file_on_disk", func(t *testing.T) {
		archiveDir := t.TempDir()
		rel := "account-1/msg-1.eml"
		full := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("raw-eml"), 0o600); err != nil {
			t.Fatal(err)
		}
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT content_version,content_path,content_bytes,content_sha256 FROM archive_eviction_intents"):
					return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel, int64(7), "sha1"}}}, nil
				case strings.Contains(query, "SELECT account_id FROM archived_messages"):
					return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(query, "UPDATE archived_messages SET content_path=''") {
					return nil, errors.New("simulated update failure")
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		if err := s.ConfigureMailArchive(archiveDir, 1024*1024); err != nil {
			t.Fatal(err)
		}
		if _, err := s.finishArchiveEvictionIntent(context.Background(), 1); err == nil {
			t.Fatal("expected error on simulated DB update failure")
		}
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("disk file must remain intact when DB update fails: %v", err)
		}
	})

	t.Run("referenced_file_is_kept_when_gc_runs_after_eviction", func(t *testing.T) {
		archiveDir := t.TempDir()
		rel := "account-1/shared.eml"
		full := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("shared-eml"), 0o600); err != nil {
			t.Fatal(err)
		}
		var dbEvictedBeforeRefCheck bool
		var sawEvicted bool
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT content_version,content_path,content_bytes,content_sha256 FROM archive_eviction_intents"):
					return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel, int64(10), "sha-shared"}}}, nil
				case strings.Contains(query, "SELECT account_id FROM archived_messages"):
					return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "SELECT account_id,content_version FROM archive_file_gc_intents"):
					return &stubRows{cols: []string{"account_id", "content_version"}, data: [][]driver.Value{{int64(1), int64(1)}}}, nil
				case strings.Contains(query, "SELECT (SELECT COUNT(*) FROM archived_messages WHERE content_path="):
					dbEvictedBeforeRefCheck = sawEvicted
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(1)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(query, "UPDATE archived_messages SET content_path=''") {
					sawEvicted = true
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		if err := s.ConfigureMailArchive(archiveDir, 1024*1024); err != nil {
			t.Fatal(err)
		}
		changed, err := s.finishArchiveEvictionIntent(context.Background(), 1)
		if err != nil || !changed {
			t.Fatalf("finishArchiveEvictionIntent got changed=%v err=%v", changed, err)
		}
		if !dbEvictedBeforeRefCheck {
			t.Fatal("DB eviction UPDATE must execute before GC reference check / unlink")
		}
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("still-referenced disk file must NOT be removed: %v", err)
		}
	})
}
