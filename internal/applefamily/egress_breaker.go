package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/netproxy"
)

var ErrEgressOpen = errors.New("EGRESS_CIRCUIT_OPEN")

// EgressOpenError wraps ErrEgressOpen with structured reason, scope, and
// remaining cooldown so HTTP/UI layers can report exact causes and Retry-After.
type EgressOpenError struct {
	Reason        string
	Scope         string // "shared" or "account"
	Fingerprint   string
	RetryAfter    time.Duration
	TrippedByRisk bool
}

func (e *EgressOpenError) Error() string {
	if e == nil {
		return ErrEgressOpen.Error()
	}
	return ErrEgressOpen.Error()
}

func (e *EgressOpenError) Unwrap() error {
	return ErrEgressOpen
}

func (e *EgressOpenError) RetryAfterDuration() time.Duration {
	if e == nil || e.RetryAfter < 0 {
		return 0
	}
	return e.RetryAfter
}

const (
	defaultRiskCascadeThreshold  = 2
	defaultRiskCascadeWindow     = 30 * time.Minute
	defaultRiskCascadeCooldown   = 30 * time.Minute
	defaultSharedRateThreshold   = 2
	defaultSharedRateWindow      = 10 * time.Minute
	defaultSharedRateCooldown    = 10 * time.Minute
	maxRiskCascadeThresholdLimit = 10
	minRiskDurationLimit         = 5 * time.Minute
	maxRiskDurationLimit         = 24 * time.Hour
	maxTrackedEventsPerCircuit   = 1024
	maxTrackedEgressCircuits     = 1024
	maxTrackedEgressPersistKeys  = 2 * maxTrackedEgressCircuits
	egressTrackingSweepInterval  = time.Minute
	egressTrackingIdleTTL        = time.Hour
)

// EgressIdentity describes the effective ordered route, not an account ID.
// Empty identity means direct. Values are digested and never retained.
type EgressIdentity struct {
	Endpoint string
	Chain    []string
	Protocol string
	// AccountID scopes rate-limit failures to a single account so one
	// account's throttling cannot open the shared egress circuit for
	// every other account on the same route (Muse wave13 item 0-2).
	// It is not part of the route fingerprint.
	AccountID int64
}

func (e EgressIdentity) Fingerprint() string {
	if e.Endpoint == "" && len(e.Chain) == 0 && e.Protocol == "" {
		return "direct"
	}
	// Only the route identifies the egress. AccountID must never leak
	// into the fingerprint, or the shared circuit silently splits per
	// account and transport failures stop being shared (Codex review
	// of wave13 0-2).
	route := struct {
		Endpoint string
		Chain    []string
		Protocol string
	}{e.Endpoint, e.Chain, e.Protocol}
	raw, _ := json.Marshal(route)
	sum := sha256.Sum256(raw)
	return "egress:" + hex.EncodeToString(sum[:])
}

type EgressSnapshot struct {
	EgressKey            string     `json:"egress_key"`
	ConsecutiveFailures  int        `json:"consecutive_failures"`
	RateLimitedCount     int        `json:"rate_limited_count"`
	Reason               string     `json:"reason"`
	LastSuccessAt        time.Time  `json:"last_success_at"`
	Fingerprint          string     `json:"fingerprint"`
	State                string     `json:"state"`
	NetworkFailures      int        `json:"network_failures"`
	RateFailures         int        `json:"rate_failures"`
	RiskFailures         int        `json:"risk_failures"`
	TrippedByRisk        bool       `json:"tripped_by_risk"`
	AffectedAccountCount int        `json:"affected_account_count"`
	TrippedAt            *time.Time `json:"tripped_at,omitempty"`
	OpenUntil            *time.Time `json:"open_until"`
	Level                int        `json:"level"`
	ProbeInFlight        bool       `json:"probe_in_flight"`
}

const persistedEgressStateVersion = 1

// PersistedEgressFailure 用于跨重启持久化网络/限流失败窗口条目。
type PersistedEgressFailure struct {
	At   time.Time `json:"at"`
	Rate bool      `json:"rate,omitempty"`
}

// PersistedEgressAccountEvent 用于跨重启持久化跨账号风控/限流级联窗口条目。
type PersistedEgressAccountEvent struct {
	AccountID int64     `json:"account_id"`
	At        time.Time `json:"at"`
}

// PersistedEgressState 为单个出口电路的完整可序列化状态快照。
type PersistedEgressState struct {
	Version          int                           `json:"version"`
	EgressKey        string                        `json:"egress_key"`
	LastSeen         time.Time                     `json:"last_seen"`
	Consecutive      int                           `json:"consecutive"`
	LastSuccess      time.Time                     `json:"last_success,omitempty"`
	Reason           string                        `json:"reason,omitempty"`
	Failures         []PersistedEgressFailure      `json:"failures,omitempty"`
	RiskEvents       []PersistedEgressAccountEvent `json:"risk_events,omitempty"`
	RateEvents       []PersistedEgressAccountEvent `json:"rate_events,omitempty"`
	RiskFailures     int                           `json:"risk_failures,omitempty"`
	TrippedByRisk    bool                          `json:"tripped_by_risk,omitempty"`
	TrippedAt        time.Time                     `json:"tripped_at,omitempty"`
	AffectedAccounts int                           `json:"affected_accounts,omitempty"`
	OpenUntil        *time.Time                    `json:"open_until,omitempty"`
	SharedRateUntil  *time.Time                    `json:"shared_rate_until,omitempty"`
	Level            int                           `json:"level,omitempty"`
}

// EgressPersistedRecord 为持久化层读写的单条出口熔断记录。
type EgressPersistedRecord struct {
	EgressKey     string     `json:"egress_key"`
	StateJSON     string     `json:"state_json"`
	OpenUntil     *time.Time `json:"open_until,omitempty"`
	TrippedByRisk bool       `json:"tripped_by_risk"`
	AffectedCount int        `json:"affected_count"`
}

// EgressStateChangeCallback 在熔断器状态发生变化后于锁外异步/同步回调持久化层。
type EgressStateChangeCallback func(ctx context.Context, key string, stateJSON string, openUntil *time.Time, trippedByRisk bool, affectedCount int)

// EgressSequencedStateChangeCallback 与 EgressStateChangeCallback 等价，但额外携带在内部锁内分配的严格单调 seq，
// 用于彻底防止高并发下释放锁后调度乱序引发的慢写倒灌。
type EgressSequencedStateChangeCallback func(ctx context.Context, key string, seq uint64, stateJSON string, openUntil *time.Time, trippedByRisk bool, affectedCount int)

type egressStateNotification struct {
	key           string
	seq           uint64
	stateJSON     string
	openUntil     *time.Time
	trippedByRisk bool
	affectedCount int
}

type egressFailure struct {
	at   time.Time
	rate bool
}

type egressAccountEvent struct {
	accountID int64
	at        time.Time
}

type egressCircuit struct {
	lastSeen         time.Time
	consecutive      int
	lastSuccess      time.Time
	reason           string
	failures         []egressFailure
	riskEvents       []egressAccountEvent
	rateEvents       []egressAccountEvent
	riskFailures     int
	trippedByRisk    bool
	trippedAt        time.Time
	affectedAccounts int
	until            time.Time
	sharedRateUntil  time.Time
	level            int
	generation       uint64
	probe            bool
}

// EgressPermit must be observed exactly once, including canceled requests.
// Its unexported fields prevent callers from admitting an unapproved probe.
type EgressPermit struct {
	owner        *EgressBreaker
	circuit      *egressCircuit
	key          string
	generation   uint64
	probe        bool
	manualBypass bool
	done         bool
	accountID    int64

	acctCircuit    *egressCircuit
	acctKey        string
	acctGeneration uint64
	acctProbe      bool
	acctBypass     bool
}

type EgressBreaker struct {
	mu                      sync.Mutex
	persistMu               sync.RWMutex
	persister               *egressBreakerPersister
	now                     func() time.Time
	threshold               int
	window                  time.Duration
	cascadeThreshold        int
	cascadeWindow           time.Duration
	cascadeCooldown         time.Duration
	sharedRateLimitWindow   time.Duration
	sharedRateLimitCooldown time.Duration
	sharedRateThreshold     int
	circuits                map[string]*egressCircuit
	persistSeq              map[string]uint64
	persistCounter          uint64
	touchedKeys             map[string]time.Time
	trackingSweptAt         time.Time
	onStateChange           EgressStateChangeCallback
	onSequencedStateChange  EgressSequencedStateChangeCallback
}

// EgressBreakerOptions applies independently to network and rate-limit counts.
// Non-positive values use the defaults: five failures within five minutes.
type EgressBreakerOptions struct {
	FailureThreshold int
	FailureWindow    time.Duration
}

func NewEgressBreakerWithOptions(clock func() time.Time, options EgressBreakerOptions) *EgressBreaker {
	if clock == nil {
		clock = time.Now
	}
	if options.FailureThreshold <= 0 {
		options.FailureThreshold = 5
	}
	options.FailureThreshold = min(options.FailureThreshold, 1024)
	if options.FailureWindow <= 0 {
		options.FailureWindow = 5 * time.Minute
	}
	return &EgressBreaker{
		now:                     clock,
		threshold:               options.FailureThreshold,
		window:                  options.FailureWindow,
		cascadeThreshold:        defaultRiskCascadeThreshold,
		cascadeWindow:           defaultRiskCascadeWindow,
		cascadeCooldown:         defaultRiskCascadeCooldown,
		sharedRateLimitWindow:   defaultSharedRateWindow,
		sharedRateLimitCooldown: defaultSharedRateCooldown,
		sharedRateThreshold:     defaultSharedRateThreshold,
		circuits:                make(map[string]*egressCircuit),
		persistSeq:              make(map[string]uint64),
		touchedKeys:             make(map[string]time.Time),
	}
}

func (b *EgressBreaker) ConfigureRiskPolicy(threshold int, window, cooldown time.Duration) {
	if b == nil {
		return
	}
	if threshold <= 0 {
		threshold = defaultRiskCascadeThreshold
	} else if threshold > maxRiskCascadeThresholdLimit {
		threshold = maxRiskCascadeThresholdLimit
	}
	if window <= 0 {
		window = defaultRiskCascadeWindow
	} else if window < minRiskDurationLimit {
		window = minRiskDurationLimit
	} else if window > maxRiskDurationLimit {
		window = maxRiskDurationLimit
	}
	if cooldown <= 0 {
		cooldown = defaultRiskCascadeCooldown
	} else if cooldown < minRiskDurationLimit {
		cooldown = minRiskDurationLimit
	} else if cooldown > maxRiskDurationLimit {
		cooldown = maxRiskDurationLimit
	}
	b.mu.Lock()
	b.cascadeThreshold = threshold
	b.cascadeWindow = window
	b.cascadeCooldown = cooldown
	b.mu.Unlock()
}

// IsOpen performs a side-effect-free read-only check of whether the shared
// route or account-scoped circuit is currently open or has an active probe.
func (b *EgressBreaker) IsOpen(identity EgressIdentity) bool {
	if b == nil {
		return false
	}
	key := identity.Fingerprint()
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	return b.circuits[key].blocks(now) || b.circuits[egressAccountKey(key, identity.AccountID)].blocks(now)
}

// IsOpenFor reports whether the circuit blocks an operation under the given
// manual-interactive mode. Manual requests bypass local egress breakers.
func (b *EgressBreaker) IsOpenFor(identity EgressIdentity, manual bool) bool {
	if manual {
		return false
	}
	return b.IsOpen(identity)
}

// RouteState performs a side-effect-free read-only lookup of a shared egress
// route fingerprint ("direct" or "egress:<sha256>"), returning "open",
// "half_open", or "closed" along with any remaining cooldown hint.
func (b *EgressBreaker) RouteState(egressKey string) (state string, retryAfter time.Duration) {
	if b == nil {
		return "closed", 0
	}
	key := strings.TrimSpace(egressKey)
	if key == "" {
		key = "direct"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.circuits[key]
	if c == nil {
		return "closed", 0
	}
	now := b.now()
	if !c.until.IsZero() && now.Before(c.until) {
		return "open", c.until.Sub(now)
	}
	if c.blocksSharedRate(now) {
		return "open", c.sharedRateUntil.Sub(now)
	}
	if !c.until.IsZero() || c.probe {
		return "half_open", 0
	}
	return "closed", 0
}

// OpenError performs a side-effect-free read-only check and returns structured
// reason, scope, and remaining cooldown if the circuit is currently open.
func (b *EgressBreaker) OpenError(identity EgressIdentity) *EgressOpenError {
	if b == nil {
		return nil
	}
	key := identity.Fingerprint()
	acctKey := egressAccountKey(key, identity.AccountID)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openErrorLocked(key, acctKey, b.now())
}

func (b *EgressBreaker) openErrorLocked(key, acctKey string, now time.Time) *EgressOpenError {
	c := b.circuits[key]
	if c.blocksCircuit(now) {
		reason := c.reason
		if reason == "" {
			if c.trippedByRisk {
				reason = "risk_cascade"
			} else {
				reason = "network"
			}
		}
		var retryAfter time.Duration
		if !c.until.IsZero() && now.Before(c.until) {
			retryAfter = c.until.Sub(now)
		}
		return &EgressOpenError{
			Reason:        reason,
			Scope:         "shared",
			Fingerprint:   key,
			RetryAfter:    retryAfter,
			TrippedByRisk: c.trippedByRisk,
		}
	}
	if c.blocksSharedRate(now) {
		return &EgressOpenError{
			Reason:        "shared_rate_limit",
			Scope:         "shared",
			Fingerprint:   key,
			RetryAfter:    c.sharedRateUntil.Sub(now),
			TrippedByRisk: false,
		}
	}
	acct := b.circuits[acctKey]
	if acct.blocksCircuit(now) {
		reason := acct.reason
		if reason == "" {
			if acct.trippedByRisk {
				reason = "risk_isolated"
			} else {
				reason = "rate_limited"
			}
		}
		var retryAfter time.Duration
		if !acct.until.IsZero() && now.Before(acct.until) {
			retryAfter = acct.until.Sub(now)
		}
		return &EgressOpenError{
			Reason:        reason,
			Scope:         "account",
			Fingerprint:   acctKey,
			RetryAfter:    retryAfter,
			TrippedByRisk: acct.trippedByRisk,
		}
	}
	if acct.blocksSharedRate(now) {
		return &EgressOpenError{
			Reason:        "shared_rate_limit",
			Scope:         "account",
			Fingerprint:   acctKey,
			RetryAfter:    acct.sharedRateUntil.Sub(now),
			TrippedByRisk: false,
		}
	}
	return nil
}

func (b *EgressBreaker) Begin(identity EgressIdentity) (*EgressPermit, error) {
	return b.begin(identity, false)
}

func (b *EgressBreaker) begin(identity EgressIdentity, manual bool) (*EgressPermit, error) {
	key := identity.Fingerprint()
	acctKey := egressAccountKey(key, identity.AccountID)
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	c := b.circuits[key]
	acct := b.circuits[acctKey]

	if manual {
		if c == nil || (acctKey != "" && acct == nil) {
			if b.reserveCircuitSlots(now, key, acctKey) {
				if c == nil {
					c = &egressCircuit{}
					b.circuits[key] = c
				}
				if acctKey != "" && acct == nil {
					acct = &egressCircuit{}
					b.circuits[acctKey] = acct
				}
			}
		}
		var (
			sharedGen    uint64
			manualBypass bool
		)
		if c == nil {
			manualBypass = true
		} else {
			c.lastSeen = now
			c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
			sharedGen = c.generation
			if c.blocksCircuit(now) || c.blocksSharedRate(now) || !c.until.IsZero() {
				manualBypass = true
			}
		}
		permit := &EgressPermit{
			owner:        b,
			circuit:      c,
			key:          key,
			generation:   sharedGen,
			probe:        false,
			manualBypass: manualBypass,
			accountID:    identity.AccountID,
		}
		if acct != nil {
			acct.lastSeen = now
			acct.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
			permit.acctCircuit = acct
			permit.acctKey = acctKey
			permit.acctGeneration = acct.generation
			permit.acctProbe = false
			permit.acctBypass = acct.blocks(now) || !acct.until.IsZero()
		} else if acctKey != "" {
			permit.acctKey = acctKey
			permit.acctBypass = true
		}
		return permit, nil
	}

	if openErr := b.openErrorLocked(key, acctKey, now); openErr != nil {
		return nil, openErr
	}
	if !b.reserveCircuitSlots(now, key, acctKey) {
		return nil, &EgressOpenError{
			Reason:      "capacity_exhausted",
			Scope:       "shared",
			Fingerprint: key,
		}
	}
	if c == nil {
		c = &egressCircuit{}
		b.circuits[key] = c
	}
	c.lastSeen = now
	c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)

	if acctKey != "" {
		if acct == nil {
			acct = &egressCircuit{}
			b.circuits[acctKey] = acct
		}
		acct.lastSeen = now
		acct.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
	}

	probe := !c.until.IsZero()
	if probe {
		c.probe = true
	}
	permit := &EgressPermit{owner: b, circuit: c, key: key, generation: c.generation, probe: probe, accountID: identity.AccountID}
	if acct != nil {
		acctProbe := !acct.until.IsZero()
		if acctProbe {
			acct.probe = true
		}
		permit.acctCircuit = acct
		permit.acctKey = acctKey
		permit.acctGeneration = acct.generation
		permit.acctProbe = acctProbe
	}
	return permit, nil
}

// SetOnStateChange 注册熔断器状态变更持久化回调；回调始终在释放内部锁后触发，避免死锁。
func (b *EgressBreaker) SetOnStateChange(cb EgressStateChangeCallback) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.onStateChange = cb
	b.onSequencedStateChange = nil
	b.mu.Unlock()
}

// SetOnSequencedStateChange 注册携带锁内严格单调序号的状态变更持久化回调。
func (b *EgressBreaker) SetOnSequencedStateChange(cb EgressSequencedStateChangeCallback) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.onSequencedStateChange = cb
	b.onStateChange = nil
	b.mu.Unlock()
}

func (b *EgressBreaker) markKeyTouchedLocked(key string) {
	if key == "" {
		return
	}
	if b.touchedKeys == nil {
		b.touchedKeys = make(map[string]time.Time)
	}
	now := b.now()
	b.touchedKeys[key] = now
	b.pruneTrackingLocked(now)
}

func (b *EgressBreaker) pruneTrackingLocked(now time.Time) {
	if now.Sub(b.trackingSweptAt) < egressTrackingSweepInterval && len(b.touchedKeys) <= maxTrackedEgressPersistKeys {
		return
	}
	b.trackingSweptAt = now
	cutoff := now.Add(-egressTrackingIdleTTL)
	for key, at := range b.touchedKeys {
		if b.circuits[key] == nil && at.Before(cutoff) {
			delete(b.touchedKeys, key)
			delete(b.persistSeq, key)
		}
	}
	for len(b.touchedKeys) > maxTrackedEgressPersistKeys {
		var oldestKey string
		var oldestAt time.Time
		for key, at := range b.touchedKeys {
			if b.circuits[key] == nil && (oldestKey == "" || at.Before(oldestAt)) {
				oldestKey, oldestAt = key, at
			}
		}
		if oldestKey == "" {
			break
		}
		delete(b.touchedKeys, oldestKey)
		delete(b.persistSeq, oldestKey)
	}
}

func (b *EgressBreaker) isLatestPersistSequence(key string, seq uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return seq != 0 && b.persistSeq[key] == seq
}

func (b *EgressBreaker) buildPersistedRecordLocked(key string, c *egressCircuit) EgressPersistedRecord {
	var openUntil *time.Time
	if !c.until.IsZero() {
		t := c.until.UTC()
		openUntil = &t
	}
	st := PersistedEgressState{
		Version:          persistedEgressStateVersion,
		EgressKey:        key,
		LastSeen:         c.lastSeen.UTC(),
		Consecutive:      c.consecutive,
		Reason:           c.reason,
		RiskFailures:     c.riskFailures,
		TrippedByRisk:    c.trippedByRisk,
		AffectedAccounts: c.affectedAccounts,
		OpenUntil:        openUntil,
		Level:            c.level,
	}
	if !c.lastSuccess.IsZero() {
		st.LastSuccess = c.lastSuccess.UTC()
	}
	if !c.trippedAt.IsZero() {
		st.TrippedAt = c.trippedAt.UTC()
	}
	if !c.sharedRateUntil.IsZero() {
		t := c.sharedRateUntil.UTC()
		st.SharedRateUntil = &t
		if openUntil == nil || t.After(*openUntil) {
			openUntil = &t
		}
	}
	if len(c.failures) > 0 {
		st.Failures = make([]PersistedEgressFailure, len(c.failures))
		for i, f := range c.failures {
			st.Failures[i] = PersistedEgressFailure{At: f.at.UTC(), Rate: f.rate}
		}
	}
	if len(c.riskEvents) > 0 {
		st.RiskEvents = make([]PersistedEgressAccountEvent, len(c.riskEvents))
		for i, ev := range c.riskEvents {
			st.RiskEvents[i] = PersistedEgressAccountEvent{AccountID: ev.accountID, At: ev.at.UTC()}
		}
	}
	if len(c.rateEvents) > 0 {
		st.RateEvents = make([]PersistedEgressAccountEvent, len(c.rateEvents))
		for i, ev := range c.rateEvents {
			st.RateEvents[i] = PersistedEgressAccountEvent{AccountID: ev.accountID, At: ev.at.UTC()}
		}
	}
	affected := c.affectedAccounts
	if d := distinctAccountEventCount(c.riskEvents); d > affected {
		affected = d
	}
	if d := distinctAccountEventCount(c.rateEvents); d > affected {
		affected = d
	}
	st.AffectedAccounts = affected
	raw, _ := json.Marshal(st)
	return EgressPersistedRecord{
		EgressKey:     key,
		StateJSON:     string(raw),
		OpenUntil:     openUntil,
		TrippedByRisk: c.trippedByRisk,
		AffectedCount: affected,
	}
}

func (b *EgressBreaker) notificationLocked(key string, c *egressCircuit) egressStateNotification {
	seq := b.advancePersistSequenceLocked(key)
	rec := b.buildPersistedRecordLocked(key, c)
	return egressStateNotification{
		key:           rec.EgressKey,
		seq:           seq,
		stateJSON:     rec.StateJSON,
		openUntil:     rec.OpenUntil,
		trippedByRisk: rec.TrippedByRisk,
		affectedCount: rec.AffectedCount,
	}
}

func (b *EgressBreaker) advancePersistSequenceLocked(key string) uint64 {
	if b.persistSeq == nil {
		b.persistSeq = make(map[string]uint64)
	}
	b.persistCounter++
	b.persistSeq[key] = b.persistCounter
	return b.persistCounter
}

func dispatchStateChanges(cb EgressStateChangeCallback, seqCB EgressSequencedStateChangeCallback, notes []egressStateNotification) {
	if (cb == nil && seqCB == nil) || len(notes) == 0 {
		return
	}
	ctx := context.Background()
	for _, n := range notes {
		if seqCB != nil {
			seqCB(ctx, n.key, n.seq, n.stateJSON, n.openUntil, n.trippedByRisk, n.affectedCount)
		}
		if cb != nil {
			cb(ctx, n.key, n.stateJSON, n.openUntil, n.trippedByRisk, n.affectedCount)
		}
	}
}

// ExportPersistedStates 导出所有存在活跃熔断或级联窗口状态的出口电路，供持久化与容器重启恢复。
func (b *EgressBreaker) ExportPersistedStates() []EgressPersistedRecord {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make([]EgressPersistedRecord, 0, len(b.circuits))
	for key, c := range b.circuits {
		c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
		if c.until.IsZero() && !c.trippedByRisk && len(c.failures) == 0 && len(c.riskEvents) == 0 && len(c.rateEvents) == 0 {
			continue
		}
		out = append(out, b.buildPersistedRecordLocked(key, c))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].EgressKey < out[j].EgressKey })
	return out
}

// RestorePersistedStates 从持久化记录恢复活跃熔断与级联窗口状态，不触发 OnStateChange 回调。
func (b *EgressBreaker) RestorePersistedStates(records []EgressPersistedRecord) int {
	if b == nil || len(records) == 0 {
		return 0
	}
	b.mu.Lock()
	var cleaned []egressStateNotification
	defer func() {
		cb, seqCB := b.onStateChange, b.onSequencedStateChange
		b.mu.Unlock()
		dispatchStateChanges(cb, seqCB, cleaned)
	}()
	now := b.now()
	if b.circuits == nil {
		b.circuits = make(map[string]*egressCircuit)
	}
	restored := 0
	maxOpenUntil := now.Add(maxRiskDurationLimit)
	for _, rec := range records {
		var st PersistedEgressState
		parsed := false
		if strings.TrimSpace(rec.StateJSON) != "" {
			if err := json.Unmarshal([]byte(rec.StateJSON), &st); err == nil {
				if st.Version != 0 && st.Version != persistedEgressStateVersion {
					continue
				}
				parsed = true
			}
		}
		key := strings.TrimSpace(rec.EgressKey)
		if key == "" && parsed {
			key = strings.TrimSpace(st.EgressKey)
		}
		if key == "" {
			continue
		}
		// 仅跳过运行期已更新/重置过，或内存中已有非空活跃状态的 key；
		// 允许恢复状态覆盖冷启动预创建的空桶，防止晚到恢复丢弃持久化熔断。
		if _, touched := b.touchedKeys[key]; touched {
			continue
		}
		if existing, exists := b.circuits[key]; exists && existing != nil &&
			(!existing.until.IsZero() || !existing.sharedRateUntil.IsZero() || existing.trippedByRisk || existing.probe ||
				existing.level > 0 || existing.consecutive > 0 || existing.riskFailures > 0 ||
				len(existing.failures) > 0 || len(existing.riskEvents) > 0 || len(existing.rateEvents) > 0) {
			continue
		}

		c := &egressCircuit{
			lastSeen: now,
			probe:    false,
		}
		if parsed {
			if !st.LastSeen.IsZero() && !st.LastSeen.After(now) {
				c.lastSeen = st.LastSeen
			}
			c.consecutive = clampInt(st.Consecutive, 0, maxTrackedEventsPerCircuit)
			if !st.LastSuccess.IsZero() && !st.LastSuccess.After(now) {
				c.lastSuccess = st.LastSuccess
			}
			c.reason = st.Reason
			c.riskFailures = clampInt(st.RiskFailures, 0, maxTrackedEventsPerCircuit)
			c.trippedByRisk = st.TrippedByRisk
			if !st.TrippedAt.IsZero() && !st.TrippedAt.After(now) {
				c.trippedAt = st.TrippedAt
			}
			c.affectedAccounts = clampInt(st.AffectedAccounts, 0, maxTrackedEventsPerCircuit)
			c.level = clampInt(st.Level, 0, 3)
			if st.OpenUntil != nil && !st.OpenUntil.IsZero() {
				until := *st.OpenUntil
				if until.After(maxOpenUntil) {
					until = maxOpenUntil
				}
				c.until = until
			}
			if len(st.Failures) > 0 {
				filtered := make([]egressFailure, 0, min(len(st.Failures), maxTrackedEventsPerCircuit))
				for _, f := range st.Failures {
					if f.At.IsZero() || f.At.After(now) {
						continue
					}
					filtered = append(filtered, egressFailure{at: f.At, rate: f.Rate})
				}
				sort.Slice(filtered, func(i, j int) bool { return filtered[i].at.Before(filtered[j].at) })
				if len(filtered) > maxTrackedEventsPerCircuit {
					filtered = filtered[len(filtered)-maxTrackedEventsPerCircuit:]
				}
				if len(filtered) > 0 {
					c.failures = filtered
				}
			}
			if len(st.RiskEvents) > 0 {
				filtered := make([]egressAccountEvent, 0, min(len(st.RiskEvents), maxTrackedEventsPerCircuit))
				for _, ev := range st.RiskEvents {
					if ev.At.IsZero() || ev.At.After(now) {
						continue
					}
					filtered = append(filtered, egressAccountEvent{accountID: ev.AccountID, at: ev.At})
				}
				sort.Slice(filtered, func(i, j int) bool { return filtered[i].at.Before(filtered[j].at) })
				if len(filtered) > maxTrackedEventsPerCircuit {
					filtered = filtered[len(filtered)-maxTrackedEventsPerCircuit:]
				}
				if len(filtered) > 0 {
					c.riskEvents = filtered
				}
			}
			if len(st.RateEvents) > 0 {
				filtered := make([]egressAccountEvent, 0, min(len(st.RateEvents), maxTrackedEventsPerCircuit))
				for _, ev := range st.RateEvents {
					if ev.At.IsZero() || ev.At.After(now) {
						continue
					}
					filtered = append(filtered, egressAccountEvent{accountID: ev.AccountID, at: ev.At})
				}
				sort.Slice(filtered, func(i, j int) bool { return filtered[i].at.Before(filtered[j].at) })
				if len(filtered) > maxTrackedEventsPerCircuit {
					filtered = filtered[len(filtered)-maxTrackedEventsPerCircuit:]
				}
				if len(filtered) > 0 {
					c.rateEvents = filtered
				}
			}
		}

		if st.SharedRateUntil != nil && !st.SharedRateUntil.IsZero() {
			until := *st.SharedRateUntil
			if until.After(maxOpenUntil) {
				until = maxOpenUntil
			}
			c.sharedRateUntil = until
		} else if rec.OpenUntil != nil && !rec.OpenUntil.IsZero() {
			until := *rec.OpenUntil
			if until.After(maxOpenUntil) {
				until = maxOpenUntil
			}
			if c.until.IsZero() || until.After(c.until) {
				c.until = until
			}
		}
		if rec.TrippedByRisk {
			c.trippedByRisk = true
		}
		if rec.AffectedCount > c.affectedAccounts {
			c.affectedAccounts = clampInt(rec.AffectedCount, 0, maxTrackedEventsPerCircuit)
		}
		if !strings.Contains(key, "|acct:") && c.reason == "shared_rate_limit" && !c.trippedByRisk {
			c.sharedRateUntil, c.until = c.until, time.Time{}
			c.reason, c.level = "", 0
		}
		isSharedKey := !strings.Contains(key, "|acct:")
		legacyCascadeCleaned := (key == "direct" && (c.trippedByRisk || c.reason == "risk_lock_cascade" || c.reason == "risk_cascade")) ||
			(isSharedKey && c.reason == "risk_lock_cascade")
		if legacyCascadeCleaned {
			c.until, c.trippedAt = time.Time{}, time.Time{}
			c.reason, c.trippedByRisk, c.level = "", false, 0
			b.markKeyTouchedLocked(key)
		}

		c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
		if legacyCascadeCleaned && (b.onStateChange != nil || b.onSequencedStateChange != nil) {
			cleaned = append(cleaned, b.notificationLocked(key, c))
		}
		if c.until.IsZero() && c.sharedRateUntil.IsZero() && !c.trippedByRisk && len(c.failures) == 0 && len(c.riskEvents) == 0 && len(c.rateEvents) == 0 {
			continue
		}
		if _, exists := b.circuits[key]; !exists && len(b.circuits) >= maxTrackedEgressCircuits {
			b.evictOldestCircuitLocked(now)
			if len(b.circuits) >= maxTrackedEgressCircuits {
				continue
			}
		}
		b.circuits[key] = c
		restored++
	}
	return restored
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}

func (b *EgressBreaker) evictOldestCircuitLocked(now time.Time) {
	oldestKey := ""
	var oldestSeen time.Time
	oldestActive := true
	for k, c := range b.circuits {
		if c == nil {
			delete(b.circuits, k)
			return
		}
		active := c.blocks(now)
		if oldestKey == "" || (!active && oldestActive) || (active == oldestActive && c.lastSeen.Before(oldestSeen)) {
			oldestKey = k
			oldestSeen = c.lastSeen
			oldestActive = active
		}
	}
	if oldestKey != "" {
		delete(b.circuits, oldestKey)
	}
}

func (b *EgressBreaker) Observe(p *EgressPermit, err error) {
	if p == nil || p.owner != b {
		return
	}
	b.ObserveWithAccount(p, p.accountID, err)
}

func (b *EgressBreaker) ObserveWithAccount(p *EgressPermit, accountID int64, err error) {
	if p == nil || p.owner != b {
		return
	}
	b.mu.Lock()
	if p.done {
		b.mu.Unlock()
		return
	}
	p.done = true
	now := b.now()
	category := egressErrorCategory(err)
	if accountID <= 0 {
		accountID = p.accountID
	}
	sharedChanged, acctChanged := b.observeLocked(
		p.circuit, p.key, p.generation, p.probe, p.manualBypass,
		p.acctCircuit, p.acctKey, p.acctGeneration, p.acctProbe, p.acctBypass,
		accountID, err, category, now,
	)
	if category > 0 || p.probe || p.acctProbe || sharedChanged || acctChanged {
		if p.circuit != nil && b.circuits[p.key] == p.circuit {
			b.markKeyTouchedLocked(p.key)
		}
		if p.acctCircuit != nil && b.circuits[p.acctKey] == p.acctCircuit {
			b.markKeyTouchedLocked(p.acctKey)
		}
	}
	cb := b.onStateChange
	seqCB := b.onSequencedStateChange
	var notes []egressStateNotification
	if (cb != nil || seqCB != nil) && (category > 0 || p.probe || p.acctProbe || sharedChanged || acctChanged) {
		if p.circuit != nil && b.circuits[p.key] == p.circuit {
			notes = append(notes, b.notificationLocked(p.key, p.circuit))
		}
		if p.acctCircuit != nil && b.circuits[p.acctKey] == p.acctCircuit {
			notes = append(notes, b.notificationLocked(p.acctKey, p.acctCircuit))
		}
	}
	b.mu.Unlock()
	dispatchStateChanges(cb, seqCB, notes)
}

// RecordRiskEvent records a risk or rate-limit event discovered outside a
// Begin/Observe permit pair (such as web login or background sync).
func (b *EgressBreaker) RecordRiskEvent(identity EgressIdentity, err error) {
	if b == nil || err == nil {
		return
	}
	category := egressErrorCategory(err)
	if category != 3 && category != 2 {
		return
	}
	key := identity.Fingerprint()
	acctKey := egressAccountKey(key, identity.AccountID)
	b.mu.Lock()
	now := b.now()
	c := b.circuits[key]
	acct := b.circuits[acctKey]
	if b.reserveCircuitSlots(now, key, acctKey) {
		if c == nil {
			c = &egressCircuit{lastSeen: now}
			b.circuits[key] = c
		}
		if acctKey != "" && acct == nil {
			acct = &egressCircuit{lastSeen: now}
			b.circuits[acctKey] = acct
		}
	}
	var sharedGen, acctGen uint64
	if c != nil {
		sharedGen = c.generation
		b.markKeyTouchedLocked(key)
	}
	if acct != nil {
		acctGen = acct.generation
		b.markKeyTouchedLocked(acctKey)
	}
	_, _ = b.observeLocked(c, key, sharedGen, false, false, acct, acctKey, acctGen, false, false, identity.AccountID, err, category, now)
	cb := b.onStateChange
	seqCB := b.onSequencedStateChange
	var notes []egressStateNotification
	if cb != nil || seqCB != nil {
		if c != nil {
			notes = append(notes, b.notificationLocked(key, c))
		}
		if acct != nil {
			notes = append(notes, b.notificationLocked(acctKey, acct))
		}
	}
	b.mu.Unlock()
	dispatchStateChanges(cb, seqCB, notes)
}

// ClearAccount fences queued callbacks and lets already-started writes finish
// before the caller deletes the account's rows. Shared routes stay intact.
func (b *EgressBreaker) ClearAccount(accountID int64) {
	if b == nil || accountID <= 0 {
		return
	}
	suffix := egressAccountKey("", accountID)
	b.persistMu.Lock()
	defer b.persistMu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := make(map[string]struct{})
	collect := func(key string) {
		if strings.HasSuffix(key, suffix) {
			keys[key] = struct{}{}
		}
	}
	for key := range b.circuits {
		collect(key)
	}
	for key := range b.persistSeq {
		collect(key)
	}
	if p := b.persister; p != nil {
		p.mu.Lock()
		for key := range p.dirty {
			collect(key)
		}
		for key := range p.lastObserved {
			collect(key)
		}
		for key := range keys {
			delete(p.dirty, key)
			delete(p.lastObserved, key)
		}
		p.mu.Unlock()
	}
	for key := range keys {
		delete(b.circuits, key)
		b.advancePersistSequenceLocked(key)
		b.markKeyTouchedLocked(key)
	}
}

func (b *EgressBreaker) Reset(fingerprint string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	c := b.circuits[fingerprint]
	if c == nil {
		b.mu.Unlock()
		return false
	}
	c.reset()
	b.markKeyTouchedLocked(fingerprint)
	cb := b.onStateChange
	seqCB := b.onSequencedStateChange
	var notes []egressStateNotification
	if cb != nil || seqCB != nil {
		notes = append(notes, b.notificationLocked(fingerprint, c))
	}
	b.mu.Unlock()
	dispatchStateChanges(cb, seqCB, notes)
	return true
}

func (b *EgressBreaker) resetAccountRisk(key string) {
	b.mu.Lock()
	c := b.circuits[key]
	if c == nil || !c.trippedByRisk {
		b.mu.Unlock()
		return
	}
	c.reset()
	b.markKeyTouchedLocked(key)
	cb, seqCB := b.onStateChange, b.onSequencedStateChange
	note := b.notificationLocked(key, c)
	b.mu.Unlock()
	dispatchStateChanges(cb, seqCB, []egressStateNotification{note})
}

func (b *EgressBreaker) ResetAll() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	count := 0
	cb := b.onStateChange
	seqCB := b.onSequencedStateChange
	var notes []egressStateNotification
	for key, c := range b.circuits {
		if !c.until.IsZero() || c.probe || c.trippedByRisk || len(c.failures) > 0 || len(c.riskEvents) > 0 || len(c.rateEvents) > 0 {
			c.reset()
			b.markKeyTouchedLocked(key)
			count++
			if cb != nil || seqCB != nil {
				notes = append(notes, b.notificationLocked(key, c))
			}
		}
	}
	b.mu.Unlock()
	dispatchStateChanges(cb, seqCB, notes)
	return count
}

func (b *EgressBreaker) observeLocked(
	shared *egressCircuit, sharedKey string, sharedGen uint64, sharedProbe, sharedBypass bool,
	acct *egressCircuit, acctKey string, acctGen uint64, acctProbe, acctBypass bool,
	accountID int64, err error, category int, now time.Time,
) (sharedChanged bool, acctChanged bool) {
	if category == 3 {
		locked := isAccountLockError(err)
		if shared != nil && b.circuits[sharedKey] == shared && sharedGen == shared.generation {
			shared.lastSeen = now
			shared.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
			var distinct int
			shared.riskEvents, distinct = recordAccountEvent(shared.riskEvents, accountID, now, b.cascadeWindow)
			shared.riskFailures++
			shared.affectedAccounts = max(shared.affectedAccounts, distinct)
			switch {
			case sharedKey == "direct":
				if sharedProbe {
					shared.probe = false
				}
			case distinct >= b.cascadeThreshold:
				shared.consecutive++
				tripCircuit(shared, now, b.cascadeCooldown, "risk_cascade", true)
			default:
				shared.consecutive++
				if sharedProbe {
					shared.probe = false
				}
			}
		}
		if acct != nil && b.circuits[acctKey] == acct && acctGen == acct.generation {
			acct.lastSeen = now
			acct.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
			acct.riskFailures++
			acct.consecutive++
			acct.affectedAccounts = 1
			reason := "risk_isolated"
			if locked {
				reason = "risk_lock_isolated"
			}
			tripCircuit(acct, now, b.cascadeCooldown, reason, true)
		}
		return false, false
	}

	if category == 2 && acctKey != "" {
		b.applyObservation(acct, acctKey, acctGen, acctProbe, err, category, true, now)
		if shared != nil && b.circuits[sharedKey] == shared && sharedGen == shared.generation {
			shared.lastSeen = now
			shared.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
			var distinct int
			shared.rateEvents, distinct = recordAccountEvent(shared.rateEvents, accountID, now, b.sharedRateLimitWindow)
			shared.affectedAccounts = max(shared.affectedAccounts, distinct)
			if distinct >= b.sharedRateThreshold {
				if until := now.Add(b.sharedRateLimitCooldown); until.After(shared.sharedRateUntil) {
					shared.sharedRateUntil = until
				}
			}
			if sharedProbe {
				shared.probe = false
			}
		}
		return false, false
	}

	if category == 0 && err == nil && (sharedBypass || acctBypass) {
		if sharedBypass {
			if shared != nil && b.circuits[sharedKey] == shared && sharedGen == shared.generation {
				shared.lastSeen = now
				shared.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
				shared.lastSuccess = now
				if !shared.trippedByRisk && shared.reason == "network" {
					shared.until = time.Time{}
					shared.failures = nil
					shared.consecutive = 0
					shared.level = 0
					shared.reason = ""
					shared.probe = false
					shared.generation++
					sharedChanged = true
				}
			}
		} else {
			b.applyObservation(shared, sharedKey, sharedGen, sharedProbe, err, category, false, now)
		}
		if acctBypass {
			if acct != nil && b.circuits[acctKey] == acct && acctGen == acct.generation {
				acct.lastSeen = now
				acct.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
				acct.lastSuccess = now
				if !acct.trippedByRisk && (!acct.until.IsZero() || acct.reason == "rate_limited" || acct.reason == "network") {
					acct.until = time.Time{}
					acct.failures = nil
					acct.consecutive = 0
					acct.level = 0
					acct.reason = ""
					acct.probe = false
					acct.generation++
					acctChanged = true
				}
			}
		} else if acct != nil {
			b.applyObservation(acct, acctKey, acctGen, acctProbe, err, category, false, now)
		}
		return sharedChanged, acctChanged
	}

	// Transport failures (category 1) indict the shared route; unscoped
	// rate-limit failures (category 2 with acct == nil) also indict it.
	sharedCounts := category == 1 || (category == 2 && acct == nil)
	b.applyObservation(shared, sharedKey, sharedGen, sharedProbe, err, category, sharedCounts, now)
	if acct != nil {
		b.applyObservation(acct, acctKey, acctGen, acctProbe, err, category, category == 2, now)
	}
	return false, false
}

func tripCircuit(c *egressCircuit, now time.Time, cooldown time.Duration, reason string, byRisk bool) {
	if cooldown <= 0 {
		cooldown = defaultRiskCascadeCooldown
	}
	if c.level < 3 {
		c.level++
	}
	until := now.Add(cooldown)
	if c.until.IsZero() || until.After(c.until) {
		c.until = until
	}
	c.reason = reason
	c.trippedByRisk = c.trippedByRisk || byRisk
	if c.trippedAt.IsZero() {
		c.trippedAt = now
	}
	c.probe = false
	c.generation++
}

func recordAccountEvent(events []egressAccountEvent, accountID int64, now time.Time, window time.Duration) ([]egressAccountEvent, int) {
	cutoff := now.Add(-window)
	filtered := events[:0]
	for _, ev := range events {
		if !ev.at.After(cutoff) {
			continue
		}
		if accountID > 0 && ev.accountID == accountID {
			continue
		}
		filtered = append(filtered, ev)
	}
	filtered = append(filtered, egressAccountEvent{accountID: accountID, at: now})
	if len(filtered) > maxTrackedEventsPerCircuit {
		drop := len(filtered) - maxTrackedEventsPerCircuit
		copy(filtered, filtered[drop:])
		filtered = filtered[:maxTrackedEventsPerCircuit]
	}
	seen := make(map[int64]struct{}, len(filtered))
	distinct := 0
	for _, ev := range filtered {
		if ev.accountID <= 0 {
			distinct++
			continue
		}
		if _, ok := seen[ev.accountID]; !ok {
			seen[ev.accountID] = struct{}{}
			distinct++
		}
	}
	out := make([]egressAccountEvent, len(filtered))
	copy(out, filtered)
	return out, distinct
}

func distinctAccountEventCount(events []egressAccountEvent) int {
	if len(events) == 0 {
		return 0
	}
	seen := make(map[int64]struct{}, len(events))
	distinct := 0
	for _, ev := range events {
		if ev.accountID <= 0 {
			distinct++
			continue
		}
		if _, ok := seen[ev.accountID]; !ok {
			seen[ev.accountID] = struct{}{}
			distinct++
		}
	}
	return distinct
}

// applyObservation folds one observation into a single circuit. counts is
// true only for the circuit this error category indicts; a probe on a
// non-indicted circuit is released without changing that circuit.
func (b *EgressBreaker) applyObservation(c *egressCircuit, key string, generation uint64, probe bool, err error, category int, counts bool, now time.Time) {
	if c == nil || b.circuits[key] != c || generation != c.generation {
		return
	}
	c.lastSeen = now
	c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
	if err == nil {
		c.consecutive = 0
		c.lastSuccess = now
		if c.until.IsZero() {
			c.reason = ""
		}
	}
	if probe {
		c.probe = false
		if err == nil {
			rateUntil, rateEvents := c.sharedRateUntil, c.rateEvents
			c.reset()
			c.sharedRateUntil, c.rateEvents = rateUntil, rateEvents
			return
		}
		if !counts {
			return
		}
	}
	if !counts || category == 0 {
		return
	}
	c.consecutive++
	if !c.trippedByRisk {
		c.reason = "network"
		if category == 2 {
			c.reason = "rate_limited"
		}
	}
	c.failures = append(c.failures, egressFailure{at: now, rate: category == 2})
	if len(c.failures) > 2*b.threshold {
		copy(c.failures, c.failures[len(c.failures)-2*b.threshold:])
		c.failures = c.failures[:2*b.threshold]
	}
	network, rate := c.counts()
	if probe || network >= b.threshold || rate >= b.threshold {
		delays := [...]time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute}
		c.level = clampInt(c.level, 0, len(delays))
		if c.level < len(delays) {
			c.level++
		}
		idx := clampInt(c.level-1, 0, len(delays)-1)
		until := now.Add(delays[idx])
		if c.until.IsZero() || until.After(c.until) {
			c.until = until
		}
		c.probe = false
		c.generation++
	}
}

func (c *egressCircuit) reset() {
	c.consecutive = 0
	c.reason = ""
	c.failures = nil
	c.riskEvents = nil
	c.rateEvents = nil
	c.riskFailures = 0
	c.trippedByRisk = false
	c.trippedAt = time.Time{}
	c.affectedAccounts = 0
	c.until = time.Time{}
	c.sharedRateUntil = time.Time{}
	c.level = 0
	c.probe = false
	c.generation++
}

func egressAccountKey(key string, accountID int64) string {
	if accountID <= 0 {
		return ""
	}
	return key + "|acct:" + strconv.FormatInt(accountID, 10)
}

func (c *egressCircuit) blocks(now time.Time) bool {
	return c.blocksCircuit(now) || c.blocksSharedRate(now)
}

func (c *egressCircuit) blocksCircuit(now time.Time) bool {
	return c != nil && (c.probe || (!c.until.IsZero() && now.Before(c.until)))
}

func (c *egressCircuit) blocksSharedRate(now time.Time) bool {
	return c != nil && now.Before(c.sharedRateUntil)
}

// Reserve both admission slots together so creating the account circuit cannot
// evict the shared circuit. Open circuits and in-flight probes take priority.
func (b *EgressBreaker) reserveCircuitSlots(now time.Time, key, acctKey string) bool {
	defer b.pruneTrackingLocked(now)
	needed := 0
	if b.circuits[key] == nil {
		needed++
	}
	if acctKey != "" && b.circuits[acctKey] == nil {
		needed++
	}
	if needed == 0 {
		return true
	}

	maxIdle := max(30*time.Minute, max(b.window, b.cascadeWindow)+15*time.Minute)
	for candidate, circuit := range b.circuits {
		if candidate != key && candidate != acctKey && !circuit.blocks(now) && now.Sub(circuit.lastSeen) > maxIdle {
			delete(b.circuits, candidate)
		}
	}
	evictions := len(b.circuits) + needed - maxTrackedEgressCircuits
	if evictions <= 0 {
		return true
	}
	// Find the oldest eligible entries before deleting any of them.
	candidates := make([]string, 0, evictions)
	for candidate, circuit := range b.circuits {
		if candidate == key || candidate == acctKey || circuit.blocks(now) {
			continue
		}
		index := sort.Search(len(candidates), func(i int) bool {
			return !b.circuits[candidates[i]].lastSeen.Before(circuit.lastSeen)
		})
		if index < evictions {
			if len(candidates) < evictions {
				candidates = append(candidates, "")
			}
			copy(candidates[index+1:], candidates[index:])
			candidates[index] = candidate
		}
	}
	if len(candidates) < evictions {
		return false
	}
	for _, candidate := range candidates {
		delete(b.circuits, candidate)
	}
	return true
}

func (b *EgressBreaker) Snapshots() []EgressSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneTrackingLocked(now)
	out := make([]EgressSnapshot, 0, len(b.circuits))
	for key, c := range b.circuits {
		c.prune(now, b.window, b.cascadeWindow, b.sharedRateLimitWindow)
		network, rate := c.counts()
		if len(c.rateEvents) > rate {
			rate = len(c.rateEvents)
		}
		riskFailures := c.riskFailures
		if len(c.riskEvents) > riskFailures {
			riskFailures = len(c.riskEvents)
		}
		affected := c.affectedAccounts
		if d := distinctAccountEventCount(c.riskEvents); d > affected {
			affected = d
		}
		if d := distinctAccountEventCount(c.rateEvents); d > affected {
			affected = d
		}
		state := "closed"
		var openUntil *time.Time
		reason := c.reason
		until := c.until
		if c.sharedRateUntil.After(until) && !c.blocksCircuit(now) {
			until, reason = c.sharedRateUntil, "shared_rate_limit"
		}
		if !until.IsZero() {
			openUntil = &until
			state = "open"
			if !now.Before(until) {
				state = "half_open"
			}
		}
		var trippedAt *time.Time
		if !c.trippedAt.IsZero() {
			t := c.trippedAt
			trippedAt = &t
		}
		out = append(out, EgressSnapshot{
			EgressKey:            key,
			ConsecutiveFailures:  c.consecutive,
			RateLimitedCount:     rate,
			Reason:               reason,
			LastSuccessAt:        c.lastSuccess,
			Fingerprint:          key,
			State:                state,
			NetworkFailures:      network,
			RateFailures:         rate,
			RiskFailures:         riskFailures,
			TrippedByRisk:        c.trippedByRisk,
			AffectedAccountCount: affected,
			TrippedAt:            trippedAt,
			OpenUntil:            openUntil,
			Level:                c.level,
			ProbeInFlight:        c.probe,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fingerprint < out[j].Fingerprint })
	return out
}

func (c *egressCircuit) prune(now time.Time, window, riskWindow, rateWindow time.Duration) {
	if !now.Before(c.sharedRateUntil) {
		c.sharedRateUntil = time.Time{}
	}
	cutoff := now.Add(-window)
	i := 0
	for i < len(c.failures) && !c.failures[i].at.After(cutoff) {
		i++
	}
	if i > 0 {
		c.failures = append([]egressFailure(nil), c.failures[i:]...)
	}
	if riskWindow > 0 && len(c.riskEvents) > 0 {
		riskCutoff := now.Add(-riskWindow)
		j := 0
		for j < len(c.riskEvents) && !c.riskEvents[j].at.After(riskCutoff) {
			j++
		}
		if j > 0 {
			c.riskEvents = append([]egressAccountEvent(nil), c.riskEvents[j:]...)
		}
	}
	if rateWindow > 0 && len(c.rateEvents) > 0 {
		rateCutoff := now.Add(-rateWindow)
		k := 0
		for k < len(c.rateEvents) && !c.rateEvents[k].at.After(rateCutoff) {
			k++
		}
		if k > 0 {
			c.rateEvents = append([]egressAccountEvent(nil), c.rateEvents[k:]...)
		}
	}
	if c.until.IsZero() && len(c.riskEvents) == 0 && len(c.rateEvents) == 0 && !c.trippedByRisk {
		c.affectedAccounts = 0
		c.riskFailures = 0
	}
}

func (c *egressCircuit) counts() (network, rate int) {
	for _, f := range c.failures {
		if f.rate {
			rate++
		} else {
			network++
		}
	}
	return
}

func isAccountLockError(err error) bool {
	return errors.Is(err, apple.ErrAccountLocked) || applenative.AccountRiskEvidence(err) == applenative.ErrAccountLocked
}

// Category 3 is high-risk account/egress rejection; category 2 is throttling;
// category 1 is a transport failure. Upstream service/protocol failures alone
// do not establish a bad egress.
func egressErrorCategory(err error) int {
	if err == nil {
		return 0
	}
	if isAccountLockError(err) ||
		errors.Is(err, apple.ErrSignInRestricted) ||
		applenative.AccountRiskEvidence(err) != nil {
		return 3
	}
	for _, local := range []error{context.Canceled, context.DeadlineExceeded,
		netproxy.ErrAuthentication,
		apple.ErrInvalidConfig, apple.ErrInvalidSession, apple.ErrAuthentication,
		apple.ErrHMEAuthentication, apple.ErrTwoFactorCode, apple.ErrTermsRequired,
		applenative.ErrAccountRepairRequired,
		applenative.ErrInvalidCredentials, applenative.ErrNativeSessionExpired,
		applenative.ErrVerificationCode, applenative.ErrCodeCooldown,
		applenative.ErrStoreTwoFactor, applenative.ErrStoreExpired} {
		if errors.Is(err, local) {
			return 0
		}
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && upstream != nil {
		if upstream.StatusCode == 429 || upstream.StatusCode == 423 {
			return 2
		}
	}
	if errors.Is(err, apple.ErrRateLimited) || errors.Is(err, applenative.ErrRateLimited) {
		return 2
	}
	var network net.Error
	if errors.As(err, &network) {
		return 1
	}
	return 0
}
