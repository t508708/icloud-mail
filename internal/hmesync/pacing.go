package hmesync

import (
	"context"
	"errors"
	"net/http"
	"time"

	"icloud-api/internal/apple"
)

type pacingObservationRepository interface {
	RecordAccountPacingThrottle(context.Context, int64, time.Time) error
}

type pacingObservedError struct{ error }

func (e *pacingObservedError) Unwrap() error        { return e.error }
func (e *pacingObservedError) PacingObserved() bool { return true }

// Explicit non-probe throttles are already observed by PauseApple*Creation.
// Plain 503 teaches pacing without changing those cooldowns. Manual probes
// are exempt from local pacing and never feed automatic pacing statistics.
func (s *Service) observePacing503(ctx context.Context, id int64, err error, probe bool) error {
	if probe {
		return err
	}
	var upstream *apple.Error
	if !errors.As(err, &upstream) || (upstream.StatusCode != http.StatusServiceUnavailable) {
		return err
	}
	if apple.IsRateLimited(err) {
		return err
	}
	var observed interface{ PacingObserved() bool }
	if errors.As(err, &observed) && observed.PacingObserved() {
		return err
	}
	if repo, ok := s.repo.(pacingObservationRepository); ok {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		if persistErr := repo.RecordAccountPacingThrottle(persistCtx, id, s.now()); persistErr != nil {
			return errors.Join(err, wrapPersistenceError(persistErr))
		}
		return &pacingObservedError{err}
	}
	return err
}
