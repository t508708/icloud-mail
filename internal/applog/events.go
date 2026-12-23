package applog

import (
	"strconv"

	"icloud-api/internal/events"
)

// SetEventBus is shared by derived handlers, including pre-existing WithAttrs.
func (h *Handler) SetEventBus(bus *events.Bus) {
	if h != nil && h.ring != nil {
		h.ring.events.Store(bus)
	}
}

func (h *Handler) publishOperationalEvent(entry Entry) {
	bus := h.ring.events.Load()
	if bus == nil {
		return
	}
	accountID, err := strconv.ParseInt(entry.Fields["account_id"], 10, 64)
	if err != nil || accountID <= 0 {
		return
	}
	kind, severity := "", "info"
	switch entry.Fields["sync_event"] {
	case "run_failed":
		kind, severity = "mail_sync", "error"
	case "run_cancelled":
		kind, severity = "mail_sync", "warn"
	}
	if entry.Fields["operation"] == "alias_demand_sync" && entry.Fields["failed_operation"] != "" {
		kind, severity = "mail_sync", "error"
	}
	// Success comes from committed mailbox publications and alias confirmations.
	if entry.Fields["auto_create_event"] == "run_failed" {
		kind, severity = "alias_create", "error"
	}
	if kind != "" {
		bus.Publish(kind, severity, accountID, entry.Time)
	}
}
