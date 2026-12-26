package applefamily

import (
	"context"
	"encoding/base64"
	"log/slog"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

type DeletedAccountCleanup struct {
	AccountID     int64
	Account       domain.Account
	HasAccount    bool
	RawDeviceID   []byte
	SidecarClient *applenative.DeviceSidecarClient
}

func (s *Service) CaptureDeletedAccountCleanup(ctx context.Context, account domain.Account) DeletedAccountCleanup {
	snap := DeletedAccountCleanup{AccountID: account.ID, Account: account, HasAccount: account.ID > 0}
	if !snap.HasAccount || s == nil || s.repo == nil || s.cipher == nil {
		return snap
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	device, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err != nil {
		slog.DebugContext(ctx, "deleted_account_device_unavailable", "account_id", account.ID)
		return snap
	}
	identity, err := s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		slog.DebugContext(ctx, "deleted_account_device_decrypt_failed", "account_id", account.ID)
		return snap
	}
	raw, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
	if err != nil || len(raw) != 16 {
		clear(raw)
		return snap
	}
	snap.RawDeviceID = raw
	if s.sidecar != nil || s.sidecarPool != nil {
		if client, sidecarErr := s.selectedSidecar(ctx, account); sidecarErr == nil {
			snap.SidecarClient = client
		}
	}
	return snap
}

// PrepareDeletedAccountCleanup 供调用方在账号记录删除前同步抓取待清理快照，返回删后可在锁外执行的清理回调。
func (s *Service) PrepareDeletedAccountCleanup(ctx context.Context, account domain.Account) func(context.Context) {
	snap := s.CaptureDeletedAccountCleanup(ctx, account)
	return func(cleanupCtx context.Context) {
		s.CleanupDeletedAccount(cleanupCtx, snap)
	}
}

func (s *Service) CleanupDeletedAccount(ctx context.Context, snap DeletedAccountCleanup) {
	defer clear(snap.RawDeviceID)
	if s == nil || s.repo == nil || snap.AccountID < 1 {
		return
	}
	s.EvictAccountTransport(snap.AccountID)
	s.clearAccountCircles(snap.AccountID)
	run := func(step string, fn func(context.Context) error) {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := fn(cctx); err != nil {
			slog.WarnContext(ctx, "deleted_account_cleanup_failed", "step", step, "account_id", snap.AccountID)
		}
	}
	run("runtime", func(cctx context.Context) error {
		return s.EvictRuntimeAccount(cctx, snap.AccountID)
	})
	if snap.HasAccount && snap.Account.ID == snap.AccountID && len(snap.RawDeviceID) == 16 && (snap.SidecarClient != nil || s.sidecar != nil) {
		run("sidecar", func(cctx context.Context) error {
			client := snap.SidecarClient
			if client == nil {
				var err error
				client, err = s.selectedSidecar(cctx, snap.Account)
				if err != nil {
					return err
				}
			}
			return client.DeleteProfile(cctx, snap.RawDeviceID)
		})
	}
	run("proxy", func(cctx context.Context) error {
		return s.DeleteAccountProxyEgressProfile(cctx, snap.AccountID)
	})
}
