package httpserver

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/service"
	"icloud-api/internal/store"
)

// SetSelfHealProbe installs a synchronous, context-aware health operation.
func (s *Server) SetSelfHealProbe(probe func(context.Context, int64) error) { s.selfHealProbe = probe }

func (s *Server) selfHealer() service.AccountSelfHealer {
	return service.AccountSelfHealer{Store: s.store, Now: s.currentTime, Probe: s.selfHealProbe}
}

func selfHealCooldownRetryAfterSeconds(state store.AccountSelfHeal, now time.Time) int64 {
	var delay time.Duration
	if state.LastProbeAt != nil {
		if until := state.LastProbeAt.Add(time.Minute); until.After(now) {
			delay = until.Sub(now)
		}
	}
	if !state.UpdatedAt.IsZero() && state.UpdatedAt.After(now) {
		if d := state.UpdatedAt.Sub(now); d > delay {
			delay = d
		}
	}
	if delay <= 0 && state.NextProbeAt != nil && state.NextProbeAt.After(now) {
		delay = state.NextProbeAt.Sub(now)
	}
	return retryAfterSecondsFromDuration(delay)
}

func (s *Server) adminSystemSLA(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	data, err := s.store.AccountSelfHealSLA(c.Request.Context(), s.now(), func(id int64) bool { return grants.allows(id, adminPermissionView) }, s.cfg.MailOnDemandOnly)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, data)
}

func (s *Server) adminAccountSelfHealProbe(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account id must be positive")
		return
	}
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	probeAccount := s.selfHealProbeAccount
	if probeAccount == nil {
		probeAccount = s.selfHealer().ProbeAccount
	}
	state, err := probeAccount(c.Request.Context(), id, true)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeAdminAPIError(c, http.StatusNotFound, "ACCOUNT_NOT_FOUND", "account not found")
		case errors.Is(err, store.ErrSelfHealBusy):
			writeAdminAPIError(c, http.StatusConflict, "SELF_HEAL_BUSY", "account probe is running")
		case errors.Is(err, store.ErrSelfHealCooldown):
			sec := selfHealCooldownRetryAfterSeconds(state, s.currentTime().UTC())
			if sec > 0 {
				writeRetryAfterSecondsHeader(c, sec)
				writeAdminAPIErrorDetails(c, http.StatusConflict, "SELF_HEAL_COOLDOWN",
					fmt.Sprintf("手动探针冷却中，请约 %d 秒后再试", sec),
					gin.H{"retry_after_seconds": sec})
			} else {
				writeAdminAPIError(c, http.StatusConflict, "SELF_HEAL_COOLDOWN", "手动探针冷却中，请稍后再试")
			}
		case errors.Is(err, store.ErrSelfHealStale):
			writeAdminAPIError(c, http.StatusConflict, "SELF_HEAL_STALE", "account probe expired")
		case errors.Is(err, store.ErrAccountDisabled):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "account is disabled")
		case errors.Is(err, service.ErrSelfHealUnavailable):
			writeAdminAPIError(c, http.StatusServiceUnavailable, "SELF_HEAL_UNAVAILABLE", "account probe is not configured")
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	actor := mustSession(c)
	s.audit(c, &actor.AdminID, actor.Username, "account.self_heal.probe", "account", strconv.FormatInt(id, 10), state.State, "state="+state.State)
	writeAdminAPIData(c, http.StatusOK, state)
}

// ProcessSelfHealOnce supports injected clocks without wall-clock waits.
func (s *Server) ProcessSelfHealOnce(ctx context.Context) error {
	return s.selfHealer().ProcessOnce(netproxy.WithoutManualEgress(ctx))
}

func selfHealWorkerInterval() time.Duration {
	return 25*time.Second + time.Duration(rand.Int64N(int64(10*time.Second)+1))
}

func (s *Server) startSelfHealWorker(ctx context.Context) func() {
	workerCtx, cancel := context.WithCancel(netproxy.WithoutManualEgress(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if err := s.ProcessSelfHealOnce(workerCtx); err != nil && workerCtx.Err() == nil {
				s.logger.Error("account self-heal processing failed")
			}
			timer := time.NewTimer(selfHealWorkerInterval())
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
