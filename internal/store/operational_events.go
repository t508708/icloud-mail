package store

import (
	"strconv"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/events"
)

// SetEventBus attaches process-local notifications without changing persistence.
func (s *Store) SetEventBus(bus *events.Bus) { s.operationalEvents.Store(bus) }

// PublishOperationalEvent accepts only catalog identifiers and numeric owners.
// Call after commit so a rolled-back write never appears in the feed.
func (s *Store) PublishOperationalEvent(kind, severity string, accountID int64, at time.Time) {
	if bus := s.operationalEvents.Load(); bus != nil {
		bus.Publish(kind, severity, accountID, at)
	}
}

func (s *Store) publishAuditEvent(log domain.AuditLog) {
	accountID := int64(0)
	if log.ResourceType == "account" {
		accountID, _ = strconv.ParseInt(log.ResourceID, 10, 64)
		if accountID < 0 {
			accountID = 0
		}
	}
	severity := "info"
	if log.Result == "failed" || log.Result == "error" || log.Result == "failure" || log.Result == "disabled" {
		severity = "error"
	}
	at := log.CreatedAt
	if at.IsZero() {
		at = s.now()
	}
	if bus := s.operationalEvents.Load(); bus != nil {
		actor := ""
		if log.AdminID != nil && *log.AdminID > 0 {
			actor = "admin:" + strconv.FormatInt(*log.AdminID, 10)
		}
		bus.PublishAudit(events.AuditIdentity{Action: log.Action, Actor: actor,
			Target: log.ResourceType + ":" + log.ResourceID}, severity, accountID, at)
	}
}
