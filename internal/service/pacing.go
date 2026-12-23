// Package service contains deterministic account scheduling decisions.
package service

import (
	"time"

	"icloud-api/internal/domain"
)

type PacingWindow = domain.PacingWindow
type AccountPacing = domain.AccountPacing

func EvaluatePacing(p AccountPacing, now time.Time) AccountPacing {
	return domain.EvaluatePacing(p, now)
}

func PacingInterval(base time.Duration, multiplier float64) time.Duration {
	return domain.PacingInterval(base, multiplier)
}
