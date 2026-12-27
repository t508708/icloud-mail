package syncer

import "time"

// MailboxChanges returns the current account change notification and a
// bounded hint for when another demand sync may be useful. It only observes
// an existing worker; it never creates or wakes one.
func (r *ActiveReceiver) MailboxChanges(accountID int64) (<-chan struct{}, time.Duration) {
	if r == nil || accountID < 1 {
		return nil, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, 0
	}
	w := r.workers[accountID]
	if w == nil || w.closed || (w.ctx != nil && w.ctx.Err() != nil) {
		return nil, 0
	}
	changed := w.changed
	now := r.now()
	if w.err != nil {
		return changed, max(w.nextTry.Sub(now), 0)
	}
	if w.generation != w.committed {
		if r.manager != nil && r.manager.syncTimeout > 0 {
			return changed, r.manager.syncTimeout
		}
		return changed, 2 * time.Minute
	}
	freshness := r.effectiveFreshnessLocked(w, now)
	return changed, max(w.lastSync.Add(freshness).Sub(now), 0)
}
