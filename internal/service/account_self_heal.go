package service

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/store"
)

var ErrSelfHealUnavailable = errors.New("account health probe is not configured")

type AccountSelfHealer struct {
	Store *store.Store
	Now   func() time.Time
	Probe func(context.Context, int64) error
}

func (h AccountSelfHealer) ProbeAccount(ctx context.Context, id int64, manual bool) (store.AccountSelfHeal, error) {
	if h.Probe == nil {
		return store.AccountSelfHeal{}, ErrSelfHealUnavailable
	}
	state, err := h.Store.BeginSelfHealProbe(ctx, id, manual, h.Now().UTC())
	if err != nil {
		return state, err
	}
	probeCtx, cancel := context.WithTimeout(store.WithSelfHealProbe(ctx, state.ProbeToken), store.SelfHealProbeTimeout)
	err = h.Probe(probeCtx, id)
	if err == nil {
		err = probeCtx.Err()
	}
	cancel()
	message := ""
	if err != nil {
		message = err.Error()
	}
	// Persist cancellation too, including shutdown or a disconnected HTTP caller.
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finishCancel()
	return h.Store.FinishSelfHealProbe(finishCtx, id, state.ProbeToken, message, h.Now().UTC())
}

func (h AccountSelfHealer) ProcessOnce(ctx context.Context) error {
	if h.Probe == nil {
		return nil
	}
	items, err := h.Store.DueAccountSelfHeal(ctx, h.Now().UTC())
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.State == "probing" {
			_, err = h.Store.FinishSelfHealProbe(ctx, item.AccountID, item.ProbeToken, "probe_timeout", h.Now().UTC())
		} else {
			_, err = h.ProbeAccount(ctx, item.AccountID, false)
		}
		if err != nil && !errors.Is(err, store.ErrSelfHealBusy) && !errors.Is(err, store.ErrSelfHealCooldown) && !errors.Is(err, store.ErrSelfHealStale) && !errors.Is(err, store.ErrAccountDisabled) && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	return nil
}
