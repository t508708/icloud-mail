package store

import (
	"context"
	"hash/maphash"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/domain"

	"github.com/jackc/pgx/v5"
)

const mailboxEpochNotifyChannel = "icloud_mailbox_epoch"

const (
	mailboxIdentityKey = iota + 1
	mailboxBindingKey
	mailboxOTPKey
	mailboxRecentKey
)

type mailboxCacheKey struct {
	kind                                int
	hash                                string
	aliasID                             int64
	root, projectSender, projectSubject string
	sender, subject, tag                string
	after                               int64
	hasAfter                            bool
	limit                               int
}

type mailboxCacheToken struct {
	epoch      uint64
	aliasEpoch uint64
}

type mailboxCacheEntry struct {
	mailboxCacheToken
	value any
}

type mailboxCacheShard struct {
	mu      sync.RWMutex
	entries map[mailboxCacheKey]mailboxCacheEntry
}

type mailboxHotCache struct {
	shards      [64]mailboxCacheShard
	shared      *sharedMailboxEpoch
	aliasMu     sync.RWMutex
	aliasEpoch  map[int64]uint64
	releaseOnce sync.Once
	releaseFn   func()
}

type sharedMailboxEpoch struct {
	epoch atomic.Uint64
	hub   atomic.Pointer[mailboxNotifyHub]
}

func (e *sharedMailboxEpoch) isListening() bool {
	if e == nil {
		return false
	}
	h := e.hub.Load()
	return h != nil && h.ready.Load()
}

type mailboxDBEndpointKey struct {
	host     string
	database string
	port     uint16
}

type mailboxNotifyHub struct {
	ready atomic.Bool

	mu        sync.Mutex
	refs      int
	retired   bool
	schemas   map[string][]*sharedMailboxEpoch
	wildcards []*sharedMailboxEpoch
	cancel    context.CancelFunc
	done      chan struct{}
	initCh    chan struct{}
}

var (
	mailboxShardSeed     = maphash.MakeSeed()
	sharedMailboxEpochs  sync.Map
	mailboxNotifyHubsMu  sync.Mutex
	mailboxNotifyHubsMap = make(map[mailboxDBEndpointKey]*mailboxNotifyHub)
)

func normalizePostgresCacheHost(host string) string {
	trimmed := strings.TrimSpace(host)
	if strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "", "localhost", "127.0.0.1", "::1", "[::1]":
		return "loopback"
	default:
		return lower
	}
}

func primarySearchSchema(searchPath string) (string, bool) {
	trimmed := strings.TrimSpace(searchPath)
	if trimmed == "" {
		return "public", false
	}
	first, _, _ := strings.Cut(trimmed, ",")
	first = strings.TrimSpace(first)
	if first == "" {
		return "public", false
	}
	if strings.Contains(first, "$user") {
		return "", true
	}
	if len(first) >= 2 && first[0] == '"' && first[len(first)-1] == '"' {
		first = strings.ReplaceAll(first[1:len(first)-1], `""`, `"`)
		if first == "" {
			return "public", false
		}
		return first, false
	}
	return strings.ToLower(first), false
}

func acquireMailboxNotifyHub(
	ctx context.Context,
	endpoint mailboxDBEndpointKey,
	baseCfg *pgx.ConnConfig,
	schema string,
	wildcard bool,
	shared *sharedMailboxEpoch,
) func() {
	mailboxNotifyHubsMu.Lock()
	hub := mailboxNotifyHubsMap[endpoint]
	if hub == nil {
		hub = &mailboxNotifyHub{
			schemas: make(map[string][]*sharedMailboxEpoch),
			initCh:  make(chan struct{}),
			done:    make(chan struct{}),
		}
		listenCfg := baseCfg.Copy()
		listenCfg.Tracer = nil
		cleanParams := make(map[string]string, len(baseCfg.RuntimeParams))
		for k, v := range baseCfg.RuntimeParams {
			if !strings.EqualFold(k, "search_path") {
				cleanParams[k] = v
			}
		}
		listenCfg.RuntimeParams = cleanParams
		loopCtx, cancel := context.WithCancel(context.Background())
		hub.cancel = cancel
		mailboxNotifyHubsMap[endpoint] = hub
		go hub.listenLoop(loopCtx, *listenCfg, hub.initCh, hub.done)
	}

	hub.mu.Lock()
	hub.refs++
	if wildcard {
		if !slices.Contains(hub.wildcards, shared) {
			hub.wildcards = append(hub.wildcards, shared)
		}
	} else {
		if !slices.Contains(hub.schemas[schema], shared) {
			hub.schemas[schema] = append(hub.schemas[schema], shared)
		}
	}
	initCh := hub.initCh
	hub.mu.Unlock()
	shared.hub.Store(hub)
	shared.epoch.Add(1)
	mailboxNotifyHubsMu.Unlock()

	select {
	case <-initCh:
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}

	return func() {
		var cancel context.CancelFunc
		var done chan struct{}

		mailboxNotifyHubsMu.Lock()
		hub.mu.Lock()
		if hub.refs > 0 {
			hub.refs--
			if hub.refs == 0 && !hub.retired {
				hub.retired = true
				hub.ready.Store(false)
				delete(mailboxNotifyHubsMap, endpoint)
				cancel = hub.cancel
				done = hub.done
				hub.cancel = nil
			}
		}
		hub.mu.Unlock()
		mailboxNotifyHubsMu.Unlock()

		if cancel != nil {
			cancel()
			if done != nil {
				<-done
			}
		}
	}
}

func (h *mailboxNotifyHub) bumpAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, list := range h.schemas {
		for _, item := range list {
			item.epoch.Add(1)
		}
	}
	for _, item := range h.wildcards {
		item.epoch.Add(1)
	}
}

func (h *mailboxNotifyHub) bumpSchema(schema string) {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		h.bumpAll()
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, item := range h.schemas[schema] {
		item.epoch.Add(1)
	}
	if lower := strings.ToLower(schema); lower != schema {
		for _, item := range h.schemas[lower] {
			item.epoch.Add(1)
		}
	}
	for _, item := range h.wildcards {
		item.epoch.Add(1)
	}
}

func (h *mailboxNotifyHub) listenLoop(ctx context.Context, cfg pgx.ConnConfig, initCh, done chan struct{}) {
	var initOnce sync.Once
	markInit := func() { initOnce.Do(func() { close(initCh) }) }
	defer func() {
		h.ready.Store(false)
		markInit()
		close(done)
	}()

	backoff := 50 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return
		}
		connectCtx, connectCancel := context.WithTimeout(ctx, 3*time.Second)
		conn, err := pgx.ConnectConfig(connectCtx, &cfg)
		connectCancel()
		if err != nil {
			markInit()
			if !sleepWithContext(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, time.Second)
			continue
		}
		listenCtx, listenCancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = conn.Exec(listenCtx, "LISTEN "+mailboxEpochNotifyChannel)
		listenCancel()
		if err != nil {
			_ = conn.Close(context.Background())
			markInit()
			if !sleepWithContext(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, time.Second)
			continue
		}

		backoff = 50 * time.Millisecond
		h.bumpAll()
		h.ready.Store(true)
		markInit()

		for {
			note, waitErr := conn.WaitForNotification(ctx)
			if waitErr != nil {
				h.ready.Store(false)
				h.bumpAll()
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				_ = conn.Close(closeCtx)
				closeCancel()
				break
			}
			h.bumpSchema(note.Payload)
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *mailboxHotCache) close() {
	c.releaseOnce.Do(func() {
		if c.releaseFn != nil {
			c.releaseFn()
		}
	})
}

func (c *mailboxHotCache) cacheable(key mailboxCacheKey) bool {
	return c.shared.isListening() &&
		len(key.hash)+len(key.root)+len(key.sender)+len(key.subject)+len(key.tag) <= 4096
}

func (c *mailboxHotCache) bump() {
	if c.shared != nil {
		c.shared.epoch.Add(1)
	}
}

func (c *mailboxHotCache) shard(key mailboxCacheKey) *mailboxCacheShard {
	return &c.shards[maphash.Comparable(mailboxShardSeed, key)%uint64(len(c.shards))]
}

// Check the generation again after reading the shard so a concurrent
// invalidation cannot turn an old entry into a hit.
func (s *Store) cachedMailbox(key mailboxCacheKey) (any, mailboxCacheToken) {
	cache := &s.mailboxCache
	if !cache.cacheable(key) {
		return nil, mailboxCacheToken{}
	}
	token := mailboxCacheToken{epoch: cache.shared.epoch.Load(), aliasEpoch: cache.aliasVersion(key.aliasID)}
	shard := cache.shard(key)
	shard.mu.RLock()
	entry, ok := shard.entries[key]
	shard.mu.RUnlock()
	current := mailboxCacheToken{epoch: cache.shared.epoch.Load(), aliasEpoch: cache.aliasVersion(key.aliasID)}
	if !cache.shared.isListening() {
		return nil, mailboxCacheToken{}
	}
	if !ok || entry.mailboxCacheToken != token || current != token {
		return nil, current
	}
	return entry.value, token
}

func (c *mailboxHotCache) put(key mailboxCacheKey, token mailboxCacheToken, value any) {
	if !c.cacheable(key) {
		return
	}
	shard := c.shard(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	c.aliasMu.RLock()
	defer c.aliasMu.RUnlock()
	if token.epoch != c.shared.epoch.Load() || token.aliasEpoch != c.aliasEpoch[key.aliasID] || !c.shared.isListening() {
		return
	}
	if shard.entries == nil {
		shard.entries = make(map[mailboxCacheKey]mailboxCacheEntry)
	}
	if _, exists := shard.entries[key]; !exists && len(shard.entries) >= 256 {
		for old := range shard.entries {
			delete(shard.entries, old)
			break
		}
	}
	shard.entries[key] = mailboxCacheEntry{mailboxCacheToken: token, value: value}
}

func (s *Store) invalidateAllMailboxCache() {
	s.mailboxCache.bump()
}

// A sibling alias can alter a binding's account totals. Advance the shared
// generation for both alias and account changes without locking the shards.
func (s *Store) invalidateAccountCache(accountID int64) { s.invalidateAllMailboxCache() }
func (s *Store) invalidateAliasCache(aliasID int64) {
	if aliasID <= 0 {
		s.invalidateAllMailboxCache()
		return
	}
	c := &s.mailboxCache
	c.aliasMu.Lock()
	if c.aliasEpoch == nil {
		c.aliasEpoch = make(map[int64]uint64)
	}
	overflowed := false
	if _, exists := c.aliasEpoch[aliasID]; !exists && len(c.aliasEpoch) >= 8192 {
		c.aliasEpoch = make(map[int64]uint64)
		overflowed = true
	}
	c.aliasEpoch[aliasID]++
	c.aliasMu.Unlock()
	if overflowed {
		s.invalidateAllMailboxCache()
		return
	}
	// Keep the legacy observable generation moving when the cache has not been
	// populated yet; populated alias entries use the per-alias generation above.
	if c.empty() && c.shared != nil {
		c.shared.epoch.Add(1)
	}
}

func (c *mailboxHotCache) empty() bool {
	for i := range c.shards {
		c.shards[i].mu.RLock()
		empty := len(c.shards[i].entries) == 0
		c.shards[i].mu.RUnlock()
		if !empty {
			return false
		}
	}
	return true
}

func (c *mailboxHotCache) aliasVersion(aliasID int64) uint64 {
	if aliasID <= 0 {
		return 0
	}
	c.aliasMu.RLock()
	version := c.aliasEpoch[aliasID]
	c.aliasMu.RUnlock()
	return version
}

type recentMailboxPage struct {
	items []domain.ArchivedMailboxMessage
	total int
}

func copyMailboxPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyRecentMailbox(items []domain.ArchivedMailboxMessage) []domain.ArchivedMailboxMessage {
	out := slices.Clone(items)
	for i := range out {
		m := &out[i]
		m.HeaderDate = copyMailboxPointer(m.HeaderDate)
		m.From = slices.Clone(m.From)
		m.To = slices.Clone(m.To)
		m.CC = slices.Clone(m.CC)
	}
	return out
}

func copyMailboxBinding(b domain.MailboxBinding) domain.MailboxBinding {
	a := &b.Alias
	a.APIKeyHash = slices.Clone(a.APIKeyHash)
	a.IMAPPasswordHash = slices.Clone(a.IMAPPasswordHash)
	a.RefreshTokenHash = slices.Clone(a.RefreshTokenHash)
	a.AccountReceiverID = copyMailboxPointer(a.AccountReceiverID)
	a.GroupID = copyMailboxPointer(a.GroupID)
	a.LastSyncedAt = copyMailboxPointer(a.LastSyncedAt)
	a.LastAccessedAt = copyMailboxPointer(a.LastAccessedAt)
	a.LatestReceivedAt = copyMailboxPointer(a.LatestReceivedAt)
	b.Account.AutoLogin = copyMailboxPointer(b.Account.AutoLogin)
	b.Account.Proxy = copyMailboxPointer(b.Account.Proxy)
	b.Account.ReceiverID = copyMailboxPointer(b.Account.ReceiverID)
	b.Account.LastSyncedAt = copyMailboxPointer(b.Account.LastSyncedAt)
	b.Account.HMEDirectorySyncedAt = copyMailboxPointer(b.Account.HMEDirectorySyncedAt)
	if b.Message != nil {
		m := *b.Message
		m.HeaderDate = copyMailboxPointer(m.HeaderDate)
		m.From = slices.Clone(m.From)
		m.To = slices.Clone(m.To)
		m.CC = slices.Clone(m.CC)
		m.Attachments = slices.Clone(m.Attachments)
		b.Message = &m
	}
	return b
}
