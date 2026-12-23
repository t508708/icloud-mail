package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestInboxSearchProjectionRecoversRestoredArchive(t *testing.T) {
	s := &Store{mailArchiveDir: t.TempDir()}
	message := domain.ArchivedMessage{Subject: "stored subject"}
	const name = "restored.eml"
	if _, _, _, err := s.readInboxSearchProjection(message, name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing archive error: %v", err)
	}
	content := "Subject: Restored message\r\nFrom: sender@example.com\r\nTo: recipient@example.com\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nRecovered archive body.\r\n"
	if err := os.WriteFile(filepath.Join(s.mailArchiveDir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	metadata, body, _, err := s.readInboxSearchProjection(message, name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metadata, "restored message") || !strings.Contains(body, "recovered archive body") {
		t.Fatalf("restored archive projection: metadata=%q body=%q", metadata, body)
	}
}

func TestInboxSearchPauseCancelsDeferredRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := inboxSearchPause(ctx, 5*time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("retry cancellation: %v", err)
	}
}
