package httpserver

import (
	"context"
	"errors"
	"time"
)

type poolRefreshHealth struct {
	FailuresTotal       int64      `json:"failures_total"`
	ConsecutiveFailures int64      `json:"consecutive_failures"`
	SkippedTotal        int64      `json:"skipped_total"`
	LastSuccessAt       *time.Time `json:"last_success_at"`
	LastError           string     `json:"last_error"`
}

func (s *Server) poolRefreshSnapshot() poolRefreshHealth {
	s.poolRefreshMu.Lock()
	defer s.poolRefreshMu.Unlock()
	return s.poolRefresh
}

func (s *Server) recordPoolRefresh(skipped int, err error) {
	now := s.now().UTC()
	s.poolRefreshMu.Lock()
	defer s.poolRefreshMu.Unlock()
	h := &s.poolRefresh
	h.SkippedTotal += int64(skipped)
	if err == nil {
		h.ConsecutiveFailures = 0
		h.LastSuccessAt = &now
		return
	}
	h.FailuresTotal++
	h.ConsecutiveFailures++
	h.LastError = "storage_error"
	if errors.Is(err, context.DeadlineExceeded) {
		h.LastError = "deadline_exceeded"
	}
	if h.ConsecutiveFailures == 3 && s.operationalEvents != nil {
		s.operationalEvents.Publish("pool_refresh", "error", 0, now)
	}
}
