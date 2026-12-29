package httpserver

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

type legacyMailStore interface {
	GetAccountSelfHeal(ctx context.Context, id int64) (store.AccountSelfHeal, error)
	GetMailboxIdentityByAPIKeyHash(ctx context.Context, hash []byte) (domain.MailboxBinding, error)
	GetLatestMessage(ctx context.Context, aliasID int64) (domain.LatestMessage, error)
	TouchAliasAccess(ctx context.Context, aliasID int64, at time.Time) error
	RecordMailJourneyLatestPicked(aliasID int64, message domain.LatestMessage, at time.Time)
	ConsumeLatestMessage(ctx context.Context, aliasID int64, expectedAPIKeyHash []byte, expectedLastSyncedAt, expectedMessageSyncedAt time.Time, uidValidity, uid uint32, consumedAt time.Time) (bool, error)
}

var legacyMailStoreOverrides sync.Map

func (s *Server) legacyStore() legacyMailStore {
	if s != nil {
		if override, ok := legacyMailStoreOverrides.Load(s); ok {
			return override.(legacyMailStore)
		}
		return s.store
	}
	return nil
}

// demandMailboxSyncBudget caps foreground on-demand IMAP refresh latency so
// upstream stalls degrade cleanly instead of holding HTTP requests open.
var demandMailboxSyncBudget = 20 * time.Second

const waitDemandRetryCap = 8 * time.Second

func (s *Server) nextWaitMailboxChange(accountID int64, lastClosed <-chan struct{}) (<-chan struct{}, time.Duration) {
	changed, nextCheck := s.mailboxChanges(accountID)
	if changed != nil && changed == lastClosed {
		changed = nil
	}
	if nextCheck > waitDemandRetryCap {
		nextCheck = waitDemandRetryCap
	}
	return changed, nextCheck
}

func withDemandSyncBudget(parent context.Context) (context.Context, context.CancelFunc) {
	if demandMailboxSyncBudget <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, demandMailboxSyncBudget)
}

func isPermanentDemandSyncFailure(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, domain.ErrIMAPAuthenticationPaused) ||
		domain.IsIMAPAuthenticationFailure(err.Error())
}

// Isolation pauses upstream work; authenticated pickup can still read archives.
func (s *Server) syncDemandMailbox(ctx context.Context, aliasID, accountID int64) error {
	err := s.demandAliasSync(ctx, aliasID)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, syncer.ErrAccountQuarantined) {
		return nil
	}
	state, stateErr := s.legacyStore().GetAccountSelfHeal(ctx, accountID)
	if stateErr == nil && state.State != "healthy" && !errors.Is(err, domain.ErrReceiveModeUnconfigured) {
		return nil
	}
	return err
}

func (s *Server) reloadVerifiedMailboxIdentity(c *gin.Context, binding domain.MailboxBinding) (domain.MailboxBinding, bool) {
	current, err := s.legacyStore().GetMailboxIdentityByAPIKeyHash(c.Request.Context(), binding.Alias.APIKeyHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "邮箱凭据已更新或邮箱已停用")
		} else {
			s.logger.Error("复核按需取件邮箱身份失败", "alias_id", binding.Alias.ID, "error", err, "request_id", requestID(c))
			s.writeAPIError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "数据库暂不可用")
		}
		return domain.MailboxBinding{}, false
	}
	if !current.Alias.Enabled || !current.Account.Enabled || current.Alias.ID != binding.Alias.ID || !secure.HashEqual(current.Alias.APIKeyHash, binding.Alias.APIKeyHash) {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "邮箱凭据已更新或邮箱已停用")
		return domain.MailboxBinding{}, false
	}
	if current.Account.ReceiveMode == domain.ReceiveModeNone {
		s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
		return domain.MailboxBinding{}, false
	}
	return current, true
}

// Demand reads wait for one bounded target-alias fetch. Reloading the binding
// prevents the same response from using pre-fetch mail or revoked credentials.
func (s *Server) refreshDemandMailbox(c *gin.Context, binding domain.MailboxBinding) (domain.MailboxBinding, bool) {
	current, syncErr, handled := s.refreshDemandMailboxForSnapshot(c, binding)
	if handled {
		return domain.MailboxBinding{}, false
	}
	if syncErr != nil {
		c.Header("Retry-After", "2")
		s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
		return domain.MailboxBinding{}, false
	}
	return current, true
}

// refreshDemandMailboxForSnapshot performs one bounded foreground sync and
// reloads verified credentials. Transient sync failures are returned to the
// caller so legacy snapshot endpoints can apply bounded freshness degradation.
func (s *Server) refreshDemandMailboxForSnapshot(c *gin.Context, binding domain.MailboxBinding) (domain.MailboxBinding, error, bool) {
	if !binding.Alias.Enabled || !binding.Account.Enabled {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "邮箱凭据已失效")
		return domain.MailboxBinding{}, nil, true
	}
	if binding.Account.ReceiveMode == domain.ReceiveModeNone {
		s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
		return domain.MailboxBinding{}, nil, true
	}
	if s.demandAliasSync == nil {
		now := time.Now().UTC()
		if s.now != nil {
			now = s.now().UTC()
		}
		s.requestMailboxSync(binding.Account.ID, now)
		return binding, nil, false
	}
	syncCtx, cancel := withDemandSyncBudget(c.Request.Context())
	err := s.syncDemandMailbox(syncCtx, binding.Alias.ID, binding.Account.ID)
	cancel()
	if err != nil {
		if errors.Is(err, domain.ErrReceiveModeUnconfigured) {
			s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
			return domain.MailboxBinding{}, nil, true
		}
		if errors.Is(err, store.ErrAccountDisabled) {
			s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "邮箱凭据已更新或邮箱已停用")
			return domain.MailboxBinding{}, nil, true
		}
		if c.Request.Context().Err() != nil || isPermanentDemandSyncFailure(err) {
			c.Header("Retry-After", "2")
			s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
			return domain.MailboxBinding{}, nil, true
		}
		current, ok := s.reloadVerifiedMailboxIdentity(c, binding)
		if !ok {
			return domain.MailboxBinding{}, nil, true
		}
		return current, err, false
	}
	current, ok := s.reloadVerifiedMailboxIdentity(c, binding)
	if !ok {
		return domain.MailboxBinding{}, nil, true
	}
	return current, nil, false
}
