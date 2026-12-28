package syncer

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRC19_ManualDemandSyncAndSafeWatchDisconnectReason(t *testing.T) {
	base := context.Background()
	if isManualDemandSync(base) {
		t.Fatal("plain context must not be marked manual demand sync")
	}
	manual := WithManualDemandSync(base)
	if !isManualDemandSync(manual) {
		t.Fatal("WithManualDemandSync must set manual demand flag")
	}

	// 验证手动点收件标记不会绕过隔离状态
	repo := newManualSyncRepo()
	fetcher := &afterPublishTestFetcher{}
	m := New(repo, afterPublishTestCipher{}, fetcher, nil, time.Minute, 1)
	if err := m.SyncAccount(manual, 1); !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("WithManualDemandSync must still respect quarantine, got %v", err)
	}

	// 验证断开原因只返回固定安全短枚举，绝不透传敏感错误原文
	if got := safeWatchDisconnectReason(nil); got != "closed" {
		t.Fatalf("nil err: got %q", got)
	}
	if got := safeWatchDisconnectReason(io.EOF); got != "eof" {
		t.Fatalf("EOF: got %q", got)
	}
	if got := safeWatchDisconnectReason(context.Canceled); got != "context_canceled" {
		t.Fatalf("Canceled: got %q", got)
	}
	if got := safeWatchDisconnectReason(context.DeadlineExceeded); got != "deadline_exceeded" {
		t.Fatalf("DeadlineExceeded: got %q", got)
	}
	secretErr := errors.New("imap auth failed for secret-token-XYZ password=12345")
	got := safeWatchDisconnectReason(secretErr)
	if got != "upstream_error" || strings.Contains(got, "secret") || strings.Contains(got, "12345") {
		t.Fatalf("unsafe disconnect reason leaked details: %q", got)
	}
}
