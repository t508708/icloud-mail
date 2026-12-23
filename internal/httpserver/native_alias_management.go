package httpserver

import (
	"context"
	"errors"

	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
)

func (s *Server) adminAPIUpdateNativeAlias(ctx context.Context, alias domain.Alias, input adminAPIUpdateAliasRequest) (bool, error) {
	if input.Label == nil && input.Note == nil && input.Enabled == nil {
		return false, nil
	}
	hme := s.hmeSyncSnapshot()
	manager, ok := hme.(HMENativeAliasManagementService)
	if !ok {
		return false, nil
	}
	account, err := s.store.GetAccount(ctx, alias.AccountID)
	if err != nil {
		return false, err
	}
	if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
		return false, nil
	}
	if input.Enabled == nil && !aliasMetadataSessionReady(ctx, hme, manager, alias.AccountID) {
		return false, nil
	}
	if input.Label != nil || input.Note != nil {
		if err := manager.PatchAliasMetadata(ctx, alias.ID, input.Label, input.Note); err != nil {
			if input.Enabled == nil && aliasMetadataLocalFallback(err) {
				return false, nil
			}
			return true, err
		}
	}
	if input.Enabled != nil {
		if *input.Enabled {
			err = manager.ReactivateAlias(ctx, alias.ID)
		} else {
			err = manager.DeactivateAlias(ctx, alias.ID)
		}
	}
	return true, err
}

func aliasMetadataSessionReady(ctx context.Context, hme HMESyncService, manager HMENativeAliasManagementService, accountID int64) bool {
	if ready, err := manager.HasNativeHME(ctx, accountID); ready || err != nil {
		// Let the operation report actual discovery errors and retain remote confirmation.
		return true
	}
	if session, err := hme.GetSession(ctx, accountID); err == nil && session.Status == hmesync.StatusAuthenticated {
		return true
	}
	if service, ok := hme.(interface {
		GetAccountSession(context.Context, int64) (hmesync.SessionInfo, error)
	}); ok {
		session, err := service.GetAccountSession(ctx, accountID)
		return err == nil && session.Status == hmesync.StatusAuthenticated
	}
	return false
}

func aliasMetadataLocalFallback(err error) bool {
	if errors.Is(err, hmesync.ErrUpstream) {
		return false
	}
	return errors.Is(err, hmesync.ErrLoginRequired) || errors.Is(err, hmesync.ErrSessionExpired) ||
		errors.Is(err, domain.ErrNativeAuthRequired) ||
		errors.Is(err, hmesync.ErrAliasNotInDirectory)
}
