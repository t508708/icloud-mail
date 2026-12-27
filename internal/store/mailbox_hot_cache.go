package store

import (
	"context"
	"hash/maphash"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/domain"

	"github.com/jackc/pgx/v5"
)

const mailboxEpochNotifyChannel = "icloud_mailbox_epoch"
const mailboxEpochNotifyChannelV2 = "icloud_mailbox_epoch_v2"

const (
	mailboxIdentityKey = iota + 1
	mailboxBindingKey
	mailboxOTPKey
	mailboxRecentKey
	mailboxPoolClientKey
	mailboxPoolLeaseKey
	mailboxAliasAuthKey
	mailboxPubGenKey
	mailboxAliasLightKey
	mailboxAccountLightKey
)

// ColdAuthGate bounds PostgreSQL misses on public authentication paths. The
// returned release callback must be called once the DB check finishes with
// authFailed indicating an invalid/expired credential.
type ColdAuthGate func(context.Context) (func(authFailed bool), error)

// AliasAuthMeta holds the minimal alias metadata needed to verify signed
// direct-link / OTP / recent-mail tokens before resolving full bindings.
type AliasAuthMeta struct {
	ID             int64
	AccountID      int64
	CredentialMode string
	APIKeyHash     []byte
}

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
	epoch, keyEpoch, aliasEpoch, accountEpoch, clientEpoch uint64
	fillFence                                              uint64
	valid                                                  bool
}

type mailboxCacheEntry struct {
	mailboxCacheToken
	value any
	bytes int
}

const mailboxShardMaxBytes = 2 << 20

type mailboxCacheShard struct {
	mu      sync.RWMutex
	entries map[mailboxCacheKey]mailboxCacheEntry
	bytes   int
	flights map[mailboxCacheKey]*mailboxColdFlight
}

type mailboxHotCache struct {
	shards      [64]mailboxCacheShard
	shared      *sharedMailboxEpoch
	releaseOnce sync.Once
	releaseFn   func()
	counts      atomic.Pointer[accountListCounts]
}

type sharedMailboxEpoch struct {
	epoch               atomic.Uint64
	aliasCountEpoch     atomic.Uint64
	hub                 atomic.Pointer[mailboxNotifyHub]
	keySlotEpoch        [65536]atomic.Uint64
	aliasSlotEpoch      [65536]atomic.Uint64
	accountSlotEpoch    [8192]atomic.Uint64
	poolClientSlotEpoch [4096]atomic.Uint64
	poolLeaseSlotEpoch  [16384]atomic.Uint64
	// A miss does not know its owner until the query returns. These fences
	// protect in-flight fills only; hits depend solely on their own slots.
	ownerFence, clientFence atomic.Uint64
	ownerMu                 sync.RWMutex
	aliasWritten            [65536]uint64
	accountWritten          [8192]uint64
	runtimeWatchers         sync.Map // *Store -> chan struct{}
}

type scopedMailboxInvalidationKey struct{}

func WithScopedMailboxInvalidation(ctx context.Context) context.Context {
	return context.WithValue(ctx, scopedMailboxInvalidationKey{}, true)
}

func scopedMailboxInvalidation(ctx context.Context) bool {
	return ctx.Value(scopedMailboxInvalidationKey{}) == true
}

func keySlotIndex(hash []byte) uint16 {
	if len(hash) < 2 {
		return 0
	}
	return uint16(hash[0])<<8 | uint16(hash[1])
}

func poolSlot(id string) uint32 {
	// FNV-1a over the identifier, without allocating a byte slice.
	h := uint32(2166136261)
	for i := 0; i < len(id); i++ {
		h = (h ^ uint32(id[i])) * 16777619
	}
	return h
}

func (e *sharedMailboxEpoch) bumpAlias(id int64) {
	i := uint64(id) & 65535
	e.ownerMu.Lock()
	e.aliasCountEpoch.Add(1)
	e.aliasSlotEpoch[i].Add(1)
	e.aliasWritten[i] = e.ownerFence.Add(1)
	e.ownerMu.Unlock()
}

func (e *sharedMailboxEpoch) bumpAccount(id int64) {
	i := uint64(id) & 8191
	e.ownerMu.Lock()
	e.aliasCountEpoch.Add(1)
	e.accountSlotEpoch[i].Add(1)
	e.accountWritten[i] = e.ownerFence.Add(1)
	e.ownerMu.Unlock()
}

func (e *sharedMailboxEpoch) bumpClient(id string) {
	if id != "" {
		e.poolClientSlotEpoch[poolSlot(id)&4095].Add(1)
		e.clientFence.Add(1)
	}
}

func (e *sharedMailboxEpoch) bumpLease(id string) {
	if id != "" {
		e.poolLeaseSlotEpoch[poolSlot(id)&16383].Add(1)
	}
}

func (e *sharedMailboxEpoch) bumpGlobal() {
	e.epoch.Add(1)
	e.aliasCountEpoch.Add(1)
}

func (s *Store) InvalidateRotatedAliases(aliasIDs []int64, accountIDs []int64, oldKeyHashes [][]byte, newKeyHashes [][]byte) {
	e := s.mailboxCache.shared
	if e == nil {
		return
	}
	for _, hashes := range [][][]byte{oldKeyHashes, newKeyHashes} {
		for _, hash := range hashes {
			if len(hash) > 0 {
				e.keySlotEpoch[keySlotIndex(hash)].Add(1)
			}
		}
	}
	for _, id := range aliasIDs {
		if id > 0 {
			e.bumpAlias(id)
		}
	}
	for _, id := range accountIDs {
		s.InvalidateAccountScope(id)
	}
}

func (s *Store) InvalidateAccountScope(accountID int64) {
	if accountID <= 0 {
		s.invalidateAllMailboxCache()
		return
	}
	if e := s.mailboxCache.shared; e != nil {
		e.bumpAccount(accountID)
	}
}

func (s *Store) InvalidatePoolClientScope(clientID string, oldTokenHash, newTokenHash string) {
	if e := s.mailboxCache.shared; e != nil {
		e.bumpClient(clientID)
		e.bumpClient(oldTokenHash)
		if newTokenHash != oldTokenHash {
			e.bumpClient(newTokenHash)
		}
	}
}

func (s *Store) InvalidatePoolLeaseScope(leaseID string, aliasID int64) {
	if e := s.mailboxCache.shared; e != nil {
		e.bumpLease(leaseID)
		if aliasID > 0 {
			e.bumpAlias(aliasID)
		}
	}
}

func (s *Store) MailboxScopeVersion(aliasID, accountID int64) (global, aliasVer, accountVer uint64, listening bool) {
	e := s.mailboxCache.shared
	if e == nil {
		return
	}
	return e.epoch.Load(), s.mailboxCache.aliasVersion(aliasID), e.accountSlotEpoch[uint64(accountID)&8191].Load(), e.isListening()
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
	mailboxShardSeed      = maphash.MakeSeed()
	sharedMailboxEpochsMu sync.Mutex
	sharedMailboxEpochs   = make(map[sharedMailboxEpochKey]*sharedMailboxEpochRef)
	mailboxNotifyHubsMu   sync.Mutex
	mailboxNotifyHubsMap  = make(map[mailboxDBEndpointKey]*mailboxNotifyHub)
)

type sharedMailboxEpochKey struct {
	host, database, schema string
	port                   uint16
}

type sharedMailboxEpochRef struct {
	epoch *sharedMailboxEpoch
	refs  int
}

func acquireSharedMailboxEpoch(key sharedMailboxEpochKey) (*sharedMailboxEpoch, func()) {
	sharedMailboxEpochsMu.Lock()
	ref := sharedMailboxEpochs[key]
	if ref == nil {
		ref = &sharedMailboxEpochRef{epoch: &sharedMailboxEpoch{}}
		sharedMailboxEpochs[key] = ref
	}
	ref.refs++
	epoch := ref.epoch
	sharedMailboxEpochsMu.Unlock()
	return epoch, sync.OnceFunc(func() {
		sharedMailboxEpochsMu.Lock()
		if current := sharedMailboxEpochs[key]; current == ref {
			ref.refs--
			if ref.refs <= 0 {
				delete(sharedMailboxEpochs, key)
			}
		}
		sharedMailboxEpochsMu.Unlock()
	})
}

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
	shared.bumpGlobal()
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
			item.bumpGlobal()
			item.refreshRuntimeWatchers()
		}
	}
	for _, item := range h.wildcards {
		item.bumpGlobal()
		item.refreshRuntimeWatchers()
	}
}

func (e *sharedMailboxEpoch) refreshRuntimeWatchers() {
	e.runtimeWatchers.Range(func(key, value any) bool {
		st := key.(*Store)
		st.activeRuntimeInstances.Store(0)
		st.invalidateLocalFastPath()
		select {
		case value.(chan struct{}) <- struct{}{}:
		default:
		}
		return true
	})
}

func (e *sharedMailboxEpoch) applyNotification(kind, data string) {
	if kind == "rt" || kind == "fp" {
		e.refreshRuntimeWatchers()
		return
	}
	if kind == "g" || data == "" {
		e.bumpGlobal()
		return
	}
	var slots string
	if kind == "k" {
		var ok bool
		slots, data, ok = strings.Cut(data, "|")
		if !ok || slots == "" {
			e.bumpGlobal()
			return
		}
	}
	ids := strings.Split(data, ",")
	if len(ids) > 256 {
		e.bumpGlobal()
		return
	}
	if slots != "" {
		keys := strings.Split(slots, ",")
		if len(keys)+len(ids) > 512 {
			e.bumpGlobal()
			return
		}
		for _, key := range keys {
			n, err := strconv.ParseUint(key, 10, 16)
			if err != nil {
				e.bumpGlobal()
				return
			}
			e.keySlotEpoch[n].Add(1)
		}
	}
	for _, id := range ids {
		if id == "" {
			e.bumpGlobal()
			return
		}
		switch kind {
		case "pc":
			e.bumpClient(id)
		case "pl":
			e.bumpLease(id)
		case "ac", "k", "m":
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil || n <= 0 {
				e.bumpGlobal()
				return
			}
			if kind == "ac" {
				e.bumpAccount(n)
			} else {
				e.bumpAlias(n)
			}
		default:
			e.bumpGlobal()
			return
		}
	}
}

func parseMailboxEpochPayload(payload string) (kind, schema, data string, ok bool) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" {
		return "", "", "", false
	}
	kind, rest, tagged := strings.Cut(trimmed, ":")
	if !tagged {
		return "g", kind, "", true
	}
	if lenStr, afterLen, hasLen := strings.Cut(rest, ":"); hasLen {
		if schemaLen, err := strconv.Atoi(lenStr); err == nil && schemaLen > 0 && schemaLen <= len(afterLen) {
			if len(afterLen) == schemaLen {
				return kind, afterLen, "", true
			}
			if afterLen[schemaLen] == ':' {
				return kind, afterLen[:schemaLen], afterLen[schemaLen+1:], true
			}
		}
	}
	switch kind {
	case "g":
		return "g", rest, "", true
	case "k", "m", "ac", "pc", "pl", "rt", "fp":
		schema, data, _ = strings.Cut(rest, ":")
		return kind, schema, data, true
	default:
		// Bare schema name that itself contains ':' (legacy v1 format).
		return "g", trimmed, "", true
	}
}

func (h *mailboxNotifyHub) bumpSchema(payload string) {
	kind, schema, data, ok := parseMailboxEpochPayload(payload)
	if !ok || len(payload) >= 7500 {
		h.bumpAll()
		return
	}
	if schema == "" {
		h.bumpAll()
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, item := range h.schemas[schema] {
		item.applyNotification(kind, data)
	}
	if lower := strings.ToLower(schema); lower != schema {
		for _, item := range h.schemas[lower] {
			item.applyNotification(kind, data)
		}
	}
	for _, item := range h.wildcards {
		item.applyNotification(kind, data)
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
		// Listen exclusively on v2 so legacy v1 schema-wide notifications emitted
		// for rolling-upgrade compatibility with older instances do not cause
		// unnecessary global cache invalidations on v2 instances.
		_, err = conn.Exec(listenCtx, "LISTEN "+mailboxEpochNotifyChannelV2)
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
	return c.shared.isListening() && key.textBytes() <= 4096
}

func (k mailboxCacheKey) textBytes() int {
	return len(k.hash) + len(k.root) + len(k.sender) + len(k.subject) + len(k.tag) + len(k.projectSender) + len(k.projectSubject)
}

func (c *mailboxHotCache) bump() {
	if c.shared != nil {
		c.shared.bumpGlobal()
	}
}

func (c *mailboxHotCache) shard(key mailboxCacheKey) *mailboxCacheShard {
	return &c.shards[maphash.Comparable(mailboxShardSeed, key)%uint64(len(c.shards))]
}

func (c *mailboxHotCache) token(key mailboxCacheKey) mailboxCacheToken {
	e := c.shared
	t := mailboxCacheToken{valid: true, epoch: e.epoch.Load(), aliasEpoch: c.aliasVersion(key.aliasID)}
	switch key.kind {
	case mailboxBindingKey, mailboxIdentityKey:
		t.keyEpoch = e.keySlotEpoch[keySlotIndex([]byte(key.hash))].Load()
		t.fillFence = e.ownerFence.Load()
	case mailboxAliasAuthKey, mailboxAliasLightKey:
		t.fillFence = e.ownerFence.Load()
	case mailboxAccountLightKey:
		t.aliasEpoch = 0
		t.accountEpoch = e.accountSlotEpoch[uint64(key.aliasID)&8191].Load()
	case mailboxPoolClientKey:
		t.keyEpoch = e.poolClientSlotEpoch[poolSlot(key.hash)&4095].Load()
		t.fillFence = e.clientFence.Load()
	case mailboxPoolLeaseKey:
		t.keyEpoch = e.poolLeaseSlotEpoch[poolSlot(key.hash)&16383].Load()
		t.fillFence = e.clientFence.Load() + e.ownerFence.Load()
	}
	return t
}

func (c *mailboxHotCache) withOwner(t mailboxCacheToken, value any) mailboxCacheToken {
	t.fillFence = 0
	switch v := value.(type) {
	case domain.MailboxBinding:
		t.aliasEpoch = c.aliasVersion(v.Alias.ID)
		t.accountEpoch = c.shared.accountSlotEpoch[uint64(v.Account.ID)&8191].Load()
	case AliasAuthMeta:
		t.aliasEpoch = c.aliasVersion(v.ID)
		t.accountEpoch = c.shared.accountSlotEpoch[uint64(v.AccountID)&8191].Load()
	case domain.Alias:
		t.aliasEpoch = c.aliasVersion(v.ID)
		t.accountEpoch = c.shared.accountSlotEpoch[uint64(v.AccountID)&8191].Load()
	case domain.Account:
		t.accountEpoch = c.shared.accountSlotEpoch[uint64(v.ID)&8191].Load()
	case PoolClient:
		t.clientEpoch = c.shared.poolClientSlotEpoch[poolSlot(v.ID)&4095].Load()
	case PoolLease:
		t.aliasEpoch = c.aliasVersion(v.AliasID)
		t.clientEpoch = c.shared.poolClientSlotEpoch[poolSlot(v.ClientID)&4095].Load()
	}
	return t
}

func (s *Store) cachedMailbox(key mailboxCacheKey) (any, mailboxCacheToken) {
	cache := &s.mailboxCache
	if !cache.cacheable(key) {
		return nil, mailboxCacheToken{}
	}
	token := cache.token(key)
	shard := cache.shard(key)
	shard.mu.RLock()
	entry, ok := shard.entries[key]
	shard.mu.RUnlock()
	if !ok || entry.mailboxCacheToken != cache.withOwner(cache.token(key), entry.value) || !cache.shared.isListening() {
		return nil, token
	}
	return entry.value, token
}

// Cache values are acyclic projections. Charge backing arrays and strings on
// insertion only; time.Location is shared and not owned by a cache entry.
func mailboxDynamicBytes(v reflect.Value) int {
	n := 0
	switch v.Kind() {
	case reflect.String:
		return v.Len()
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			return int(v.Elem().Type().Size()) + mailboxDynamicBytes(v.Elem())
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return 0
		}
		for i := 0; i < v.NumField(); i++ {
			n += mailboxDynamicBytes(v.Field(i))
		}
	case reflect.Slice:
		n = v.Cap() * int(v.Type().Elem().Size())
		if v.Type().Elem().Kind() != reflect.Uint8 {
			for i := 0; i < v.Len() && n <= mailboxShardMaxBytes; i++ {
				n += mailboxDynamicBytes(v.Index(i))
			}
		}
	}
	return n
}

// A cold lookup learns the owner only after SQL. Compare that owner's last
// write against the snapshot rather than rejecting all overlapping fills.
func (c *mailboxHotCache) validFill(key mailboxCacheKey, token mailboxCacheToken, value any) bool {
	now := c.token(key)
	if token == now {
		return true
	}
	var alias, account int64
	switch v := value.(type) {
	case domain.MailboxBinding:
		alias, account = v.Alias.ID, v.Account.ID
	case AliasAuthMeta:
		alias, account = v.ID, v.AccountID
	case domain.Alias:
		alias, account = v.ID, v.AccountID
	default:
		return false
	}
	now.fillFence = token.fillFence
	return now == token && c.shared.aliasWritten[uint64(alias)&65535] <= token.fillFence &&
		c.shared.accountWritten[uint64(account)&8191] <= token.fillFence
}

func (c *mailboxHotCache) put(key mailboxCacheKey, token mailboxCacheToken, value any) {
	if !token.valid || value == nil || !c.cacheable(key) {
		return
	}
	size := int(reflect.TypeFor[mailboxCacheKey]().Size()+reflect.TypeFor[mailboxCacheEntry]().Size()+reflect.TypeOf(value).Size()) + key.textBytes() + mailboxDynamicBytes(reflect.ValueOf(value))
	if size > mailboxShardMaxBytes {
		return
	}
	shard := c.shard(key)
	shard.mu.Lock()
	defer shard.mu.Unlock()
	c.shared.ownerMu.RLock()
	entryToken := c.withOwner(token, value)
	valid := c.validFill(key, token, value)
	c.shared.ownerMu.RUnlock()
	if !valid || !c.shared.isListening() {
		return
	}
	if shard.entries == nil {
		shard.entries = make(map[mailboxCacheKey]mailboxCacheEntry)
	}
	if old, ok := shard.entries[key]; ok {
		shard.bytes -= old.bytes
		delete(shard.entries, key)
	}
	for _, staleOnly := range []bool{true, false} {
		if len(shard.entries) < 256 && shard.bytes+size <= mailboxShardMaxBytes {
			break
		}
		for old, entry := range shard.entries {
			if staleOnly && entry.mailboxCacheToken == c.withOwner(c.token(old), entry.value) {
				continue
			}
			shard.bytes -= entry.bytes
			delete(shard.entries, old)
			if len(shard.entries) < 256 && shard.bytes+size <= mailboxShardMaxBytes {
				break
			}
		}
	}
	shard.bytes += size
	shard.entries[key] = mailboxCacheEntry{mailboxCacheToken: entryToken, value: value, bytes: size}
}

func (s *Store) invalidateAllMailboxCache() {
	s.mailboxCache.bump()
}

func (s *Store) invalidateAccountCache(accountID int64) { s.InvalidateAccountScope(accountID) }
func (s *Store) invalidateAliasCache(aliasID int64) {
	if aliasID <= 0 {
		s.invalidateAllMailboxCache()
		return
	}
	if e := s.mailboxCache.shared; e != nil {
		e.bumpAlias(aliasID)
		if e.hub.Load() == nil {
			e.bumpGlobal()
		}
	}
}

func (c *mailboxHotCache) aliasVersion(aliasID int64) uint64 {
	if aliasID <= 0 || c.shared == nil {
		return 0
	}
	return c.shared.aliasSlotEpoch[uint64(aliasID)&65535].Load()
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

func copyAliasAuthMeta(m AliasAuthMeta) AliasAuthMeta {
	m.APIKeyHash = slices.Clone(m.APIKeyHash)
	return m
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
	b.Account.DirectDeliveryEmails = slices.Clone(b.Account.DirectDeliveryEmails)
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
