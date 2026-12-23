// Package events keeps a bounded, process-local operational feed. Publications
// contain catalog text and numeric account identities, never source payloads.
package events

import (
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"
)

const Capacity = 512
const WindowMinutes = 15
const MaxSubscribers = 128

var ErrSubscriberLimit = errors.New("event subscriber limit reached")

type Route struct {
	Name  string            `json:"name"`
	Query map[string]string `json:"query"`
}

type Event struct {
	Seq         uint64    `json:"seq"`
	UID         string    `json:"uid"`
	Kind        string    `json:"kind"`
	Action      string    `json:"action,omitempty"`
	Severity    string    `json:"severity"`
	AccountID   int64     `json:"account_id"`
	Badge       string    `json:"badge"`
	BadgeEN     string    `json:"badge_en,omitempty"`
	Title       string    `json:"title"`
	TitleEN     string    `json:"title_en,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	SummaryEN   string    `json:"summary_en,omitempty"`
	RepeatCount int       `json:"repeat_count,omitempty"`
	Meta        string    `json:"meta"`
	MetaEN      string    `json:"meta_en,omitempty"`
	OccurredAt  time.Time `json:"occurred_at"`
	Route       Route     `json:"route"`
}

type Bucket struct {
	Minute string `json:"minute"`
	// Events counts every accepted publication by occurred_at, before feed limits.
	Events       int64 `json:"events"`
	SyncOK       int64 `json:"sync_ok"`
	AliasCreated int64 `json:"alias_created"`
	Errors       int64 `json:"errors"`
}

type Throughput struct {
	WindowMinutes int      `json:"window_minutes"`
	Buckets       []Bucket `json:"buckets"`
	Truncated     bool     `json:"truncated"`
}

type Snapshot struct {
	LatestSeq  uint64     `json:"latest_seq"`
	Items      []Event    `json:"items"`
	Throughput Throughput `json:"throughput"`
	Resync     bool       `json:"resync"`
}

type minuteCounts struct {
	minute    int64
	total     Bucket
	accounts  map[int64]Bucket
	truncated bool
}

type Bus struct {
	mu          sync.Mutex
	ring        [Capacity]*Event // immutable after publication
	seq         uint64
	minutes     [WindowMinutes]minuteCounts
	subs        map[*Subscription]struct{}
	audits      [Capacity]auditPublication
	auditCursor uint64
}

type AuditIdentity struct {
	Action, Actor, Target string
}

type auditPublication struct {
	identity AuditIdentity
	at       time.Time
	seq      uint64
	severity string
}

func New() *Bus { return &Bus{subs: make(map[*Subscription]struct{})} }

// Publish performs bounded memory work. Subscriber channels carry wakeups,
// not payloads: a slow reader never holds the publisher waiting for delivery.
// Text and routes are constructed here to keep arbitrary log fields out.
func (b *Bus) Publish(kind, severity string, accountID int64, at time.Time) uint64 {
	return b.publish(kind, severity, accountID, at, nil)
}

func (b *Bus) PublishAudit(identity AuditIdentity, severity string, accountID int64, at time.Time) uint64 {
	switch identity.Action {
	case "key_rotation_status", "key_rotation_inventory", "pool_claim", "pool_commit":
		return 0
	}
	return b.publish("audit", severity, accountID, at, &identity)
}

func (b *Bus) publish(kind, severity string, accountID int64, at time.Time, audit *AuditIdentity) uint64 {
	if accountID < 0 {
		return 0
	}
	if severity != "warn" && severity != "error" {
		severity = "info"
	}
	copyText, ok := buildOperationalEventCopy(kind, severity, accountID, audit)
	if !ok {
		return 0
	}
	// The challenge publisher uses warn for a new request, including automatic ones.
	if kind == "auth_challenge" && severity == "warn" {
		severity = "info"
	}
	route := copyText.route
	if at.IsZero() {
		at = time.Now()
	}
	at = at.UTC()
	query := map[string]string{}
	if route == "records" {
		query["tab"] = "runtime"
		if kind == "audit" {
			query["tab"] = "audit"
		}
	}
	if accountID > 0 {
		key := "account_id"
		if route == "devices" {
			key = "account"
		}
		query[key] = fmt.Sprint(accountID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if audit != nil {
		// A bad password retry can produce a write in each authentication layer.
		// Keep the most recent event and its count instead of letting it bury the
		// operational stream for the next hour.
		if severity == "error" && isFailedSignInAction(audit.Action) {
			for i := range b.audits {
				previous := &b.audits[i]
				if previous.seq == 0 || previous.severity != "error" || previous.identity != *audit || at.Sub(previous.at) < 0 || at.Sub(previous.at) > time.Hour {
					continue
				}
				item := b.ring[(previous.seq-1)%Capacity]
				if item == nil || item.Seq != previous.seq || item.AccountID != accountID {
					continue
				}
				// Keep the UID for replacement in the feed, advance the replay cursor.
				updated := *item
				updated.RepeatCount = max(2, item.RepeatCount+1)
				updated.OccurredAt = at
				updated.Title = fmt.Sprintf("登录失败 ×%d（已聚合）", updated.RepeatCount)
				updated.TitleEN = fmt.Sprintf("Failed sign-in ×%d (aggregated)", updated.RepeatCount)
				updated.Summary, updated.SummaryEN = updated.Title, updated.TitleEN
				b.ring[(previous.seq-1)%Capacity] = nil
				previous.at, previous.seq = at, b.seq+1
				return b.appendLocked(&updated)
			}
		}
		for _, previous := range b.audits {
			delta := at.Sub(previous.at)
			if !previous.at.IsZero() && previous.identity == *audit && previous.severity == severity && delta > -5*time.Second && delta < 5*time.Second {
				return 0
			}
		}
		b.audits[b.auditCursor%Capacity] = auditPublication{identity: *audit, at: at, seq: b.seq + 1, severity: severity}
		b.auditCursor++
	}
	return b.appendLocked(&Event{
		UID: fmt.Sprintf("ev-%d", b.seq+1), Kind: kind, Action: copyText.action,
		Severity: severity, AccountID: accountID,
		Badge: copyText.badgeZH, BadgeEN: copyText.badgeEN,
		Title: copyText.titleZH, TitleEN: copyText.titleEN,
		Summary: copyText.summaryZH, SummaryEN: copyText.summaryEN,
		Meta: copyText.metaZH, MetaEN: copyText.metaEN,
		OccurredAt: at, Route: Route{Name: route, Query: query},
	})
}

func (b *Bus) appendLocked(e *Event) uint64 {
	b.seq++
	e.Seq = b.seq
	b.ring[(b.seq-1)%Capacity] = e
	minute := e.OccurredAt.Unix() / 60
	index := minute % WindowMinutes
	if index < 0 {
		index += WindowMinutes
	}
	counts := &b.minutes[index]
	if counts.accounts == nil || counts.minute < minute {
		*counts = minuteCounts{minute: minute, accounts: make(map[int64]Bucket)}
	}
	if counts.minute == minute {
		addCount(&counts.total, e.Kind, e.Severity)
		value, exists := counts.accounts[e.AccountID]
		if exists || len(counts.accounts) < Capacity {
			addCount(&value, e.Kind, e.Severity)
			counts.accounts[e.AccountID] = value
		} else {
			counts.truncated = true
		}
	}
	for sub := range b.subs {
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
	return b.seq
}

func isFailedSignInAction(action string) bool {
	action = safeCatalogAction(action)
	return action == "login" || action == "admin.login" || action == "auth.login" || action == "admin_login"
}

func addCount(value *Bucket, kind, severity string) {
	value.Events++
	if severity == "error" {
		value.Errors++
	}
	if severity == "info" && kind == "mail_sync" {
		value.SyncOK++
	}
	if severity == "info" && kind == "alias_create" {
		value.AliasCreated++
	}
}

// Snapshot filters before applying the limit, including throughput. Account
// zero represents an unscoped event and must be denied to scoped readers.
func (b *Bus) Snapshot(since uint64, limit int, now time.Time, allows func(int64) bool) Snapshot {
	return b.snapshot(since, limit, now, allows, true)
}

// Replay skips throughput entirely for stream subscribers.
func (b *Bus) Replay(since uint64, allows func(int64) bool) Snapshot {
	return b.snapshot(since, Capacity, time.Time{}, allows, false)
}

type accountCount struct {
	bucket int
	id     int64
	count  Bucket
}

func (b *Bus) snapshot(since uint64, limit int, now time.Time, allows func(int64) bool, stats bool) Snapshot {
	if limit < 1 || limit > Capacity {
		limit = Capacity
	}
	global := stats && allows != nil && allows(0)
	var retained [Capacity]*Event
	var counts []accountCount
	b.mu.Lock()
	result := Snapshot{LatestSeq: b.seq}
	start := uint64(1)
	if b.seq >= Capacity {
		start = b.seq - Capacity + 1
	}
	result.Resync = since > b.seq || (since > 0 && since < start-1)
	if !result.Resync && since != 0 {
		start = since + 1
	}
	n := 0
	if stats || !result.Resync {
		for seq := start; seq <= b.seq; seq++ {
			if e := b.ring[(seq-1)%Capacity]; e != nil {
				retained[n] = e
				n++
			}
		}
	}
	end := now.Unix() / 60
	if stats {
		result.Throughput, counts = b.countersLocked(end, global, allows != nil)
	}
	b.mu.Unlock()

	// Run caller predicates outside the lock. Clone only the returned page.
	selected := retained[:0]
	for _, e := range retained[:n] {
		if allows != nil && allows(e.AccountID) {
			selected = append(selected, e)
			if since != 0 && len(selected) == limit {
				break
			}
		}
	}
	if len(selected) > limit {
		selected = selected[len(selected)-limit:]
	}
	result.Items = make([]Event, len(selected))
	for i, e := range selected {
		result.Items[i] = *e
		result.Items[i].Route.Query = maps.Clone(e.Route.Query)
	}
	for _, value := range counts {
		if allows(value.id) {
			bucket := &result.Throughput.Buckets[value.bucket]
			bucket.Events += value.count.Events
			bucket.SyncOK += value.count.SyncOK
			bucket.AliasCreated += value.count.AliasCreated
			bucket.Errors += value.count.Errors
		}
	}
	for i := range result.Throughput.Buckets {
		minute := end - int64(WindowMinutes-1-i)
		result.Throughput.Buckets[i].Minute = time.Unix(minute*60, 0).UTC().Format("15:04")
	}
	return result
}

func (b *Bus) countersLocked(end int64, global, readable bool) (Throughput, []accountCount) {
	t := Throughput{WindowMinutes: WindowMinutes, Buckets: make([]Bucket, WindowMinutes)}
	first := end - WindowMinutes + 1
	size := 0
	for i := range b.minutes {
		m := &b.minutes[i]
		if m.minute < first || m.minute > end {
			continue
		}
		if global {
			t.Buckets[m.minute-first] = m.total
		} else if readable {
			size += len(m.accounts)
			t.Truncated = t.Truncated || m.truncated
		}
	}
	if size == 0 {
		return t, nil
	}
	counts := make([]accountCount, 0, size)
	for i := range b.minutes {
		m := &b.minutes[i]
		if m.minute >= first && m.minute <= end {
			for id, count := range m.accounts {
				counts = append(counts, accountCount{int(m.minute - first), id, count})
			}
		}
	}
	return t, counts
}

type Subscription struct {
	bus  *Bus
	wake chan struct{}
}

func (b *Bus) Subscribe() (*Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) >= MaxSubscribers {
		return nil, ErrSubscriberLimit
	}
	sub := &Subscription{bus: b, wake: make(chan struct{}, 1)}
	b.subs[sub] = struct{}{}
	return sub, nil
}

func (s *Subscription) Wake() <-chan struct{} { return s.wake }
func (s *Subscription) Close()                { s.bus.mu.Lock(); delete(s.bus.subs, s); s.bus.mu.Unlock() }
