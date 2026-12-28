package syncer

import (
	"context"
	"errors"
	"time"

	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/store"
)

var ErrAccountQuarantined = errors.New("account is isolated pending health probe")

// isEgressPacedError reports whether err is a local IMAP egress pacing/breaker
// deferral, which must never be recorded as an upstream sync failure or counted
// toward account self-heal quarantine.
func isEgressPacedError(err error) bool {
	return errors.Is(err, mailfetch.ErrEgressPaced)
}

type selfHealRepository interface {
	GetAccountSelfHeal(context.Context, int64) (store.AccountSelfHeal, error)
}

func (m *Manager) selfHealManaged() bool {
	_, ok := m.repo.(selfHealRepository)
	return ok
}

func (m *Manager) isValidSelfHealProbe(ctx context.Context, id int64) bool {
	token := store.SelfHealProbeToken(ctx)
	if token == "" || id < 1 || m == nil {
		return false
	}
	repo, ok := m.repo.(selfHealRepository)
	if !ok {
		return false
	}
	state, err := repo.GetAccountSelfHeal(ctx, id)
	if err != nil {
		return false
	}
	return state.State == "probing" && state.ProbeToken != "" && state.ProbeToken == token
}

func isAccountSelfHealIsolated(ctx context.Context, repo any, id int64) bool {
	if id < 1 {
		return false
	}
	r, ok := repo.(selfHealRepository)
	if !ok {
		return false
	}
	if ctx == nil || ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
	}
	state, err := r.GetAccountSelfHeal(ctx, id)
	return err == nil && state.State != "" && state.State != "healthy"
}

func (m *Manager) isSelfHealIsolated(ctx context.Context, id int64) bool {
	if m == nil {
		return false
	}
	return isAccountSelfHealIsolated(ctx, m.repo, id)
}

func (m *Manager) allowSelfHealSync(ctx context.Context, id int64) error {
	if m.accountLocked(ctx, id) {
		return ErrAccountQuarantined
	}
	repo, ok := m.repo.(selfHealRepository)
	if !ok {
		return nil
	}
	state, err := repo.GetAccountSelfHeal(ctx, id)
	if err != nil {
		return err
	}
	if state.State == "healthy" || state.State == "probing" && state.ProbeToken != "" && state.ProbeToken == store.SelfHealProbeToken(ctx) {
		return nil
	}
	return ErrAccountQuarantined
}
