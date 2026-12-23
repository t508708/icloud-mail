package domain

import "time"

// MailboxSyncStaleAfter bounds self-heal SLA availability windows only.
// It must not drive anomaly, todo, or health judgments: in on-demand
// mode a quiet account is idle, not failing (user ruling 2026-12-08).
const MailboxSyncStaleAfter = 24 * time.Hour

func RequiresPeriodicMailboxSync(a Account) bool {
	return a.ReceiveMode != ReceiveModeNone && (a.ReceiveMode == ReceiveModeIMAP || a.ReceiverID != nil || a.LastSyncedAt != nil)
}
