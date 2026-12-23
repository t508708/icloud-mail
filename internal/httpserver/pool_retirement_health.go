package httpserver

import (
	"context"
	"time"

	"icloud-api/internal/store"
)

type poolRetirementHealth struct {
	Status       string                                  `json:"status"`
	LastPassAt   time.Time                               `json:"last_pass_at"`
	SkippedTotal int64                                   `json:"skipped_total"`
	Recovery     store.PoolAliasRetirementRecoveryResult `json:"recovery"`
}

func (s *Server) poolRetirementSnapshot() poolRetirementHealth {
	runtime := &s.poolAliasRetirementJobs
	runtime.healthMu.Lock()
	defer runtime.healthMu.Unlock()
	h := runtime.health
	if h.Status == "" {
		h.Status = "idle"
	}
	return h
}

func (s *Server) runPoolRetirementObservationPass(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, store.PoolAliasRetirementPassTimeout)
	defer cancel()
	recovery, recoveryErr := s.store.InterruptStalePoolAliasRetirementJobsResult(ctx)
	jobs, listErr := s.store.ListPoolAliasRetirementObservations(ctx, store.PoolAliasRetirementCandidateLimit)
	runtime := &s.poolAliasRetirementJobs
	runtime.healthMu.Lock()
	before := runtime.health.SkippedTotal
	runtime.healthMu.Unlock()
	if listErr == nil {
		s.observePoolAliasRetirementJobs(ctx, jobs)
	}
	if parent.Err() != nil {
		return
	}
	runtime.healthMu.Lock()
	defer runtime.healthMu.Unlock()
	runtime.health.Recovery = recovery
	runtime.health.LastPassAt = s.now()
	runtime.health.SkippedTotal += int64(recovery.Skipped)
	runtime.health.Status = "healthy"
	if recoveryErr != nil || listErr != nil || runtime.health.SkippedTotal != before {
		runtime.health.Status = "degraded"
	}
}
