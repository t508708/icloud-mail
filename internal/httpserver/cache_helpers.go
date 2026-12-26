package httpserver

import (
	"container/list"
	"context"
	"hash/fnv"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

const (
	emlPreviewCacheShards      = 16
	emlPreviewCacheMaxEntries  = 2048
	emlPreviewCacheMaxBytes    = 64 << 20
	archivedPreviewBatchWorker = 4

	dashboardSummaryCacheTTL     = 3 * time.Second
	accountHealthSummaryCacheTTL = 4 * time.Second
	eventAuthCacheTTL            = 5 * time.Second
	eventAuthCacheMaxEntries     = 1024
	readCacheMaxEntries          = 512
)

// singleflightGroup deduplicates concurrent in-flight computations per key
// without requiring external module dependencies.
type singleflightGroup[K comparable, V any] struct {
	mu    sync.Mutex
	calls map[K]*singleflightCall[V]
}

type singleflightCall[V any] struct {
	done chan struct{}
	val  V
	err  error
}

func (g *singleflightGroup[K, V]) Do(ctx context.Context, key K, fn func(context.Context) (V, error)) (V, error) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[K]*singleflightCall[V])
	}
	if call, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-ctx.Done():
			var zero V
			return zero, ctx.Err()
		}
	}
	call := &singleflightCall[V]{done: make(chan struct{})}
	g.calls[key] = call
	g.mu.Unlock()

	go func() {
		defer func() {
			g.mu.Lock()
			delete(g.calls, key)
			g.mu.Unlock()
			close(call.done)
		}()
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		call.val, call.err = fn(runCtx)
	}()

	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

type ttlCacheEntry[V any] struct {
	val       V
	expiresAt time.Time
}

type ttlSingleflightCache[K comparable, V any] struct {
	ttl        time.Duration
	maxEntries int
	version    atomic.Uint64
	mu         sync.RWMutex
	entries    map[K]ttlCacheEntry[V]
	sf         singleflightGroup[K, V]
}

func newTTLSingleflightCache[K comparable, V any](ttl time.Duration, maxEntries int) *ttlSingleflightCache[K, V] {
	if maxEntries <= 0 {
		maxEntries = readCacheMaxEntries
	}
	return &ttlSingleflightCache[K, V]{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[K]ttlCacheEntry[V]),
	}
}

func (c *ttlSingleflightCache[K, V]) Version() uint64 {
	return c.version.Load()
}

func (c *ttlSingleflightCache[K, V]) Invalidate() {
	c.version.Add(1)
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func (c *ttlSingleflightCache[K, V]) GetOrLoad(ctx context.Context, key K, now time.Time, loader func(context.Context) (V, error)) (V, error) {
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.val, nil
	}
	startVer := c.version.Load()
	val, err := c.sf.Do(ctx, key, func(runCtx context.Context) (V, error) {
		c.mu.RLock()
		cached, hit := c.entries[key]
		c.mu.RUnlock()
		if hit && now.Before(cached.expiresAt) {
			return cached.val, nil
		}
		loaded, loadErr := loader(runCtx)
		if loadErr != nil {
			var zero V
			return zero, loadErr
		}
		if c.version.Load() == startVer {
			c.store(key, loaded, now)
		}
		return loaded, nil
	})
	return val, err
}

func (c *ttlSingleflightCache[K, V]) store(key K, val V, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[K]ttlCacheEntry[V])
	}
	if len(c.entries) >= c.maxEntries {
		for k, entry := range c.entries {
			if !now.Before(entry.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			clear(c.entries)
		}
	}
	c.entries[key] = ttlCacheEntry[V]{
		val:       val,
		expiresAt: now.Add(c.ttl),
	}
}

type dashboardSummaryResponse struct {
	store.DashboardSummary
	StandbyDegradedCount int          `json:"standby_degraded_count"`
	SLASummary           dashboardSLA `json:"sla_summary"`
}

type dashboardSummaryCacheKey struct {
	version        uint64
	todayStartUnix int64
	grantsKey      string
}

type accountHealthSummaryCacheKey struct {
	version   uint64
	grantsKey string
}

// emlPreviewCacheKey uniquely identifies an immutable archived .eml preview
// payload and HTML sanitization mode.
type emlPreviewCacheKey struct {
	MessageID         int64
	AliasID           int64
	ContentSHA256     string
	ContentBytes      int64
	ContentPath       string
	AllowRemoteImages bool
}

type emlPreviewCachedValue struct {
	MessageID           string
	InReplyTo           string
	Subject             string
	From                []domain.MailAddress
	To                  []domain.MailAddress
	CC                  []domain.MailAddress
	SentAt              *string
	ExtractedOTP        string
	TextBody            string
	SafeHTML            string
	HasHTML             bool
	RemoteImagesBlocked bool
	Snippet             string
	ContentState        string
	BodyTruncated       bool
	Attachments         []domain.Attachment
}

func (v emlPreviewCachedValue) clone() emlPreviewCachedValue {
	cp := v
	if v.SentAt != nil {
		s := *v.SentAt
		cp.SentAt = &s
	}
	if v.From != nil {
		cp.From = append([]domain.MailAddress(nil), v.From...)
	}
	if v.To != nil {
		cp.To = append([]domain.MailAddress(nil), v.To...)
	}
	if v.CC != nil {
		cp.CC = append([]domain.MailAddress(nil), v.CC...)
	}
	if v.Attachments != nil {
		cp.Attachments = append([]domain.Attachment(nil), v.Attachments...)
	}
	return cp
}

func estimateEMLPreviewBytes(v emlPreviewCachedValue) int64 {
	var total int64 = 256
	total += int64(len(v.MessageID) + len(v.InReplyTo) + len(v.Subject) + len(v.ExtractedOTP))
	total += int64(len(v.TextBody) + len(v.SafeHTML) + len(v.Snippet) + len(v.ContentState))
	if v.SentAt != nil {
		total += int64(len(*v.SentAt)) + 16
	}
	for _, addr := range v.From {
		total += int64(len(addr.Name)+len(addr.Email)+len(addr.DisplayEmail)) + 32
	}
	for _, addr := range v.To {
		total += int64(len(addr.Name)+len(addr.Email)+len(addr.DisplayEmail)) + 32
	}
	for _, addr := range v.CC {
		total += int64(len(addr.Name)+len(addr.Email)+len(addr.DisplayEmail)) + 32
	}
	for _, att := range v.Attachments {
		total += int64(len(att.Filename)+len(att.ContentType)) + 48
	}
	return total
}

type emlPreviewCacheEntry struct {
	key  emlPreviewCacheKey
	val  emlPreviewCachedValue
	size int64
}

type emlPreviewCacheShard struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	usedBytes  int64
	lru        *list.List
	items      map[emlPreviewCacheKey]*list.Element
}

type emlPreviewCache struct {
	shards [emlPreviewCacheShards]emlPreviewCacheShard
}

func newEMLPreviewCache(maxEntries int, maxBytes int64) *emlPreviewCache {
	if maxEntries <= 0 {
		maxEntries = emlPreviewCacheMaxEntries
	}
	if maxBytes <= 0 {
		maxBytes = emlPreviewCacheMaxBytes
	}
	perShardEntries := max(1, maxEntries/emlPreviewCacheShards)
	perShardBytes := max(int64(4096), maxBytes/emlPreviewCacheShards)
	c := &emlPreviewCache{}
	for i := range c.shards {
		c.shards[i] = emlPreviewCacheShard{
			maxEntries: perShardEntries,
			maxBytes:   perShardBytes,
			lru:        list.New(),
			items:      make(map[emlPreviewCacheKey]*list.Element, perShardEntries),
		}
	}
	return c
}

func (c *emlPreviewCache) shardFor(key emlPreviewCacheKey) *emlPreviewCacheShard {
	h := fnv.New64a()
	var buf [25]byte
	putU64 := func(off int, v uint64) {
		buf[off] = byte(v)
		buf[off+1] = byte(v >> 8)
		buf[off+2] = byte(v >> 16)
		buf[off+3] = byte(v >> 24)
		buf[off+4] = byte(v >> 32)
		buf[off+5] = byte(v >> 40)
		buf[off+6] = byte(v >> 48)
		buf[off+7] = byte(v >> 56)
	}
	putU64(0, uint64(key.MessageID))
	putU64(8, uint64(key.AliasID))
	putU64(16, uint64(key.ContentBytes))
	if key.AllowRemoteImages {
		buf[24] = 1
	}
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(key.ContentSHA256))
	_, _ = h.Write([]byte(key.ContentPath))
	return &c.shards[h.Sum64()%emlPreviewCacheShards]
}

func (c *emlPreviewCache) Get(key emlPreviewCacheKey) (emlPreviewCachedValue, bool) {
	if c == nil || key.ContentSHA256 == "" {
		return emlPreviewCachedValue{}, false
	}
	sh := c.shardFor(key)
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if elem, ok := sh.items[key]; ok {
		sh.lru.MoveToFront(elem)
		return elem.Value.(*emlPreviewCacheEntry).val.clone(), true
	}
	return emlPreviewCachedValue{}, false
}

func (c *emlPreviewCache) Put(key emlPreviewCacheKey, val emlPreviewCachedValue) {
	if c == nil || key.ContentSHA256 == "" {
		return
	}
	size := estimateEMLPreviewBytes(val)
	sh := c.shardFor(key)
	if size > sh.maxBytes {
		return
	}
	stored := val.clone()
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if elem, ok := sh.items[key]; ok {
		entry := elem.Value.(*emlPreviewCacheEntry)
		sh.usedBytes -= entry.size
		entry.val = stored
		entry.size = size
		sh.usedBytes += size
		sh.lru.MoveToFront(elem)
	} else {
		entry := &emlPreviewCacheEntry{key: key, val: stored, size: size}
		elem := sh.lru.PushFront(entry)
		sh.items[key] = elem
		sh.usedBytes += size
	}
	for len(sh.items) > sh.maxEntries || sh.usedBytes > sh.maxBytes {
		back := sh.lru.Back()
		if back == nil {
			break
		}
		evicted := sh.lru.Remove(back).(*emlPreviewCacheEntry)
		delete(sh.items, evicted.key)
		sh.usedBytes -= evicted.size
	}
}

func (s *Server) previewCache() *emlPreviewCache {
	if s == nil {
		return nil
	}
	s.readCacheInitOnce.Do(s.initReadCaches)
	return s.emlPreviewCache
}

type archivedPreviewTask struct {
	rootAddress       string
	msg               domain.ArchivedMailboxMessage
	latestFallback    *domain.LatestMessage
	allowRemoteImages bool
}

// buildArchivedPreviewsBatch builds archived previews preserving input order,
// bounding concurrent disk/MIME/HTML work to at most 4 workers for cache misses.
func (s *Server) buildArchivedPreviewsBatch(ctx context.Context, tasks []archivedPreviewTask) ([]inboxMessageDTO, error) {
	n := len(tasks)
	if n == 0 {
		return nil, nil
	}
	results := make([]inboxMessageDTO, n)
	if n == 1 {
		dto, err := s.previewFromArchivedMessageContext(ctx, tasks[0].rootAddress, tasks[0].msg, tasks[0].latestFallback, tasks[0].allowRemoteImages)
		if err != nil {
			return nil, err
		}
		results[0] = dto
		return results, nil
	}

	workers := min(archivedPreviewBatchWorker, n)
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var next atomic.Int64
	var firstErrMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if workCtx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= n {
					return
				}
				task := tasks[idx]
				dto, err := s.previewFromArchivedMessageContext(workCtx, task.rootAddress, task.msg, task.latestFallback, task.allowRemoteImages)
				if err != nil {
					firstErrMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					firstErrMu.Unlock()
					return
				}
				results[idx] = dto
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return results, nil
}

type eventAuthCacheEntry struct {
	revision        uint64
	adminID         int64
	passwordVersion int64
	session         domain.Session
	grants          *adminGrantSnapshot
	expiresAt       time.Time
}

type eventAuthCache struct {
	ttl        time.Duration
	maxEntries int
	mu         sync.RWMutex
	entries    map[string]eventAuthCacheEntry
}

func newEventAuthCache(ttl time.Duration, maxEntries int) *eventAuthCache {
	if maxEntries <= 0 {
		maxEntries = eventAuthCacheMaxEntries
	}
	return &eventAuthCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]eventAuthCacheEntry),
	}
}

func (c *eventAuthCache) Get(sessionHash string, rev uint64, adminID, passwordVersion int64, now time.Time) (domain.Session, *adminGrantSnapshot, bool) {
	if c == nil || sessionHash == "" {
		return domain.Session{}, nil, false
	}
	c.mu.RLock()
	entry, ok := c.entries[sessionHash]
	c.mu.RUnlock()
	if !ok {
		return domain.Session{}, nil, false
	}
	if entry.revision != rev || entry.adminID != adminID || entry.passwordVersion != passwordVersion {
		return domain.Session{}, nil, false
	}
	if !now.Before(entry.expiresAt) || !entry.session.ExpiresAt.After(now) {
		return domain.Session{}, nil, false
	}
	return entry.session, entry.grants, true
}

func (c *eventAuthCache) Set(sessionHash string, rev uint64, session domain.Session, grants *adminGrantSnapshot, now time.Time) {
	if c == nil || sessionHash == "" || grants == nil {
		return
	}
	exp := now.Add(c.ttl)
	if session.ExpiresAt.Before(exp) {
		exp = session.ExpiresAt
	}
	if !exp.After(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]eventAuthCacheEntry)
	}
	if len(c.entries) >= c.maxEntries {
		for k, e := range c.entries {
			if e.revision != rev || !now.Before(e.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			clear(c.entries)
		}
	}
	c.entries[sessionHash] = eventAuthCacheEntry{
		revision:        rev,
		adminID:         session.AdminID,
		passwordVersion: session.PasswordVersion,
		session:         session,
		grants:          grants,
		expiresAt:       exp,
	}
}

func (c *eventAuthCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func (s *Server) initReadCaches() {
	if s.emlPreviewCache == nil {
		s.emlPreviewCache = newEMLPreviewCache(emlPreviewCacheMaxEntries, emlPreviewCacheMaxBytes)
	}
	if s.dashboardSummaryCache == nil {
		s.dashboardSummaryCache = newTTLSingleflightCache[dashboardSummaryCacheKey, dashboardSummaryResponse](dashboardSummaryCacheTTL, readCacheMaxEntries)
	}
	if s.accountHealthSummaryCache == nil {
		s.accountHealthSummaryCache = newTTLSingleflightCache[accountHealthSummaryCacheKey, adminAccountHealthSummary](accountHealthSummaryCacheTTL, readCacheMaxEntries)
	}
	if s.eventAuthCache == nil {
		s.eventAuthCache = newEventAuthCache(eventAuthCacheTTL, eventAuthCacheMaxEntries)
	}
}

func (s *Server) getDashboardSummaryCache() *ttlSingleflightCache[dashboardSummaryCacheKey, dashboardSummaryResponse] {
	s.readCacheInitOnce.Do(s.initReadCaches)
	return s.dashboardSummaryCache
}

func (s *Server) getAccountHealthSummaryCache() *ttlSingleflightCache[accountHealthSummaryCacheKey, adminAccountHealthSummary] {
	s.readCacheInitOnce.Do(s.initReadCaches)
	return s.accountHealthSummaryCache
}

func (s *Server) getEventAuthCache() *eventAuthCache {
	s.readCacheInitOnce.Do(s.initReadCaches)
	return s.eventAuthCache
}

func (s *Server) invalidateDashboardSummaryCache() {
	if s == nil {
		return
	}
	s.getDashboardSummaryCache().Invalidate()
}

func (s *Server) invalidateAccountHealthCache() {
	if s == nil {
		return
	}
	s.getAccountHealthSummaryCache().Invalidate()
}

func (s *Server) invalidateAdminReadCaches() {
	if s == nil {
		return
	}
	s.invalidateDashboardSummaryCache()
	s.invalidateAccountHealthCache()
}

// adminAPICacheInvalidation invalidates short-TTL read caches after any
// successful state-mutating admin API request so writes are immediately visible.
func (s *Server) adminAPICacheInvalidation() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		if c == nil || c.Request == nil {
			return
		}
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		if c.Writer.Status() < http.StatusBadRequest {
			s.invalidateAdminReadCaches()
		}
	}
}
