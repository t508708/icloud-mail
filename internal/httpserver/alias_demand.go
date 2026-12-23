package httpserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

// Isolation pauses upstream work; authenticated pickup can still read archives.
func (s *Server) syncDemandMailbox(ctx context.Context, aliasID, accountID int64) error {
	err := s.demandAliasSync(ctx, aliasID)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, syncer.ErrAccountQuarantined) {
		return nil
	}
	state, stateErr := s.store.GetAccountSelfHeal(ctx, accountID)
	if stateErr == nil && state.State != "healthy" && !errors.Is(err, domain.ErrReceiveModeUnconfigured) {
		return nil
	}
	return err
}

// Demand reads wait for one bounded target-alias fetch. Reloading the binding
// prevents the same response from using pre-fetch mail or revoked credentials.
func (s *Server) refreshDemandMailbox(c *gin.Context, binding domain.MailboxBinding) (domain.MailboxBinding, bool) {
	if !binding.Alias.Enabled || !binding.Account.Enabled {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "邮箱凭据已失效")
		return domain.MailboxBinding{}, false
	}
	if binding.Account.ReceiveMode == domain.ReceiveModeNone {
		s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
		return domain.MailboxBinding{}, false
	}
	if s.demandAliasSync == nil {
		s.requestMailboxSync(binding.Account.ID, s.now())
		return binding, true
	}
	if err := s.syncDemandMailbox(c.Request.Context(), binding.Alias.ID, binding.Account.ID); err != nil {
		if errors.Is(err, domain.ErrReceiveModeUnconfigured) {
			s.writeAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
			return domain.MailboxBinding{}, false
		}
		c.Header("Retry-After", "2")
		s.writeAPIError(c, http.StatusServiceUnavailable, "SYNC_UNAVAILABLE", "本次按需取件尚未完成，请稍后刷新取件地址")
		return domain.MailboxBinding{}, false
	}
	current, err := s.store.GetMailboxIdentityByAPIKeyHash(c.Request.Context(), binding.Alias.APIKeyHash)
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
