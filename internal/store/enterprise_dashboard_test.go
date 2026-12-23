package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanStaleArchiveTempFiles(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := &Store{now: func() time.Time { return now }}
	if err := s.ConfigureMailArchive(t.TempDir(), 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.mailArchiveDir, "account-7"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{
		"source-reset-account-7-old":    3 * time.Hour,
		"source-reset-account-7-recent": 2 * time.Hour,
		"source-reset-account-x-old":    3 * time.Hour,
		"unrelated":                     3 * time.Hour,
	} {
		root := filepath.Join(s.MailArchiveTempDir(), name)
		if err := os.MkdirAll(filepath.Join(root, "archive", "sub"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(root, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	unlock := s.lockMailArchiveAccount(7)
	active := s.cleanStaleArchiveTempFiles(30 * time.Minute)
	unlock()
	if active != 0 {
		t.Fatalf("removed %d active or unrelated entries", active)
	}
	if cleaned := s.cleanStaleArchiveTempFiles(30 * time.Minute); cleaned != 1 {
		t.Fatalf("removed %d entries, want 1", cleaned)
	}
	if _, err := os.Stat(filepath.Join(s.MailArchiveTempDir(), "source-reset-account-7-old")); !os.IsNotExist(err) {
		t.Fatalf("old reset directory remained: %v", err)
	}
}
