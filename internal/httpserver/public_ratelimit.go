package httpserver

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

const publicRateMaxBuckets = 16384

type publicRateBucket struct {
	key        string
	tokens     float64
	at         time.Time
	warnAt     time.Time
	warned     bool
	suppressed int
}

type publicRateLimiter struct {
	shards   [64]publicRateShard
	failures [64]publicFailureShard
	negative [64]negativeTokenShard
}

func publicRateBucketCount(l *publicRateLimiter) int {
	if l == nil {
		return 0
	}
	total := 0
	for i := range l.shards {
		l.shards[i].mu.Lock()
		total += len(l.shards[i].items)
		l.shards[i].mu.Unlock()
	}
	return total
}

type publicRateShard struct {
	mu    sync.Mutex
	items map[string]*list.Element
	lru   list.List
}
type publicFailureShard struct {
	mu    sync.Mutex
	items map[string]publicFailureWindow
}
type negativeTokenShard struct {
	mu    sync.Mutex
	items map[string]time.Time
}

// publicFailureWindow counts credential failures from one client IP. Failures
// are the only requests that must never fall back to a silent archive read.
type publicFailureWindow struct {
	count    int
	inFlight int
	resetAt  time.Time
}

const (
	publicFailureMaxKeys          = 8192
	publicFailureWindowD          = time.Minute
	publicCleanIPFailureTolerance = 5
	coldAuthSemWaitTimeout        = time.Second
	publicAuthEnforceCtxKey       = "public_auth_enforce"
	publicAuthFailureKeyCtxKey    = "public_auth_failure_key"
	publicAuthFailureLimitCtxKey  = "public_auth_failure_limit"
	publicAuthTokenCtxKey         = "public_auth_token"
	publicAuthFailureCountedKey   = "public_auth_failure_counted"
	// A hard per-IP budget bounds database authentication work even when the
	// soft limiter downgrades pickup reads to silent archive responses.
)

func publicShard(key string) int {
	h := uint64(14695981039346656037)
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= 1099511628211
	}
	h ^= h >> 33
	return int(h & 63)
}

// publicAuthFailureLimit is the number of failed credential attempts one IP may
// make per minute before every public surface answers 429.
func publicAuthFailureLimit(ipPerMin int) int {
	return min(120, max(60, ipPerMin/2))
}

func (s *publicFailureShard) ensureWindowLocked(now time.Time, key string) publicFailureWindow {
	if s.items == nil {
		s.items = make(map[string]publicFailureWindow)
	}
	window, ok := s.items[key]
	if ok && now.Before(window.resetAt) {
		return window
	}
	if !ok && len(s.items) >= publicFailureMaxKeys/64 {
		for k, w := range s.items {
			if !now.Before(w.resetAt) && w.inFlight <= 0 {
				delete(s.items, k)
			}
		}
		if len(s.items) >= publicFailureMaxKeys/64 {
			// Keep the busiest offenders; drop the least active entry.
			var weakest string
			weakestCount := int(^uint(0) >> 1)
			for k, w := range s.items {
				if score := w.count + w.inFlight; score < weakestCount {
					weakest, weakestCount = k, score
				}
			}
			delete(s.items, weakest)
		}
	}
	return publicFailureWindow{resetAt: now.Add(publicFailureWindowD)}
}

func (l *publicRateLimiter) failureRetry(now time.Time, key string, limit int) time.Duration {
	s := &l.failures[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	window, ok := s.items[key]
	if !ok || !now.Before(window.resetAt) || window.count+window.inFlight < limit {
		return 0
	}
	return max(window.resetAt.Sub(now), time.Millisecond)
}

func (l *publicRateLimiter) failureCount(now time.Time, key string) int {
	s := &l.failures[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	window, ok := s.items[key]
	if !ok || !now.Before(window.resetAt) {
		return 0
	}
	return window.count
}

func (l *publicRateLimiter) recordFailure(now time.Time, key string) {
	s := &l.failures[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	window := s.ensureWindowLocked(now, key)
	window.count++
	s.items[key] = window
}

// tryRecordFailure atomically records one authentication failure if the IP is
// still strictly below limit (accounting for in-flight cold checks). Once at
// or above limit, it returns the remaining retry window without incrementing.
func (l *publicRateLimiter) tryRecordFailure(now time.Time, key string, limit int) time.Duration {
	s := &l.failures[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	window := s.ensureWindowLocked(now, key)
	if limit > 0 && window.count+window.inFlight >= limit {
		return max(window.resetAt.Sub(now), time.Millisecond)
	}
	window.count++
	s.items[key] = window
	return 0
}

// reserveFailureBudget reserves one pessimistic in-flight failure slot under
// the per-IP auth failure ceiling. Concurrent cold-auth misses therefore can
// never collectively exceed limit (120/min) failures.
func (l *publicRateLimiter) reserveFailureBudget(now time.Time, key string, limit int) (func(nowFn func() time.Time, failed bool) bool, time.Duration) {
	s := &l.failures[publicShard(key)]
	s.mu.Lock()
	window := s.ensureWindowLocked(now, key)
	if limit > 0 && window.count+window.inFlight >= limit {
		retry := max(window.resetAt.Sub(now), time.Millisecond)
		s.mu.Unlock()
		return nil, retry
	}
	window.inFlight++
	reservedReset := window.resetAt
	s.items[key] = window
	s.mu.Unlock()

	var once sync.Once
	return func(nowFn func() time.Time, failed bool) bool {
		counted := false
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			w, ok := s.items[key]
			if ok && w.resetAt.Equal(reservedReset) {
				if w.inFlight > 0 {
					w.inFlight--
				}
				if failed {
					w.count++
					counted = true
				}
				s.items[key] = w
				return
			}
			if failed {
				ts := now
				if nowFn != nil {
					ts = nowFn()
				}
				nw := s.ensureWindowLocked(ts, key)
				nw.count++
				s.items[key] = nw
				counted = true
			}
		})
		return counted
	}, 0
}

type publicRateDecision struct {
	dimension  string
	retry      time.Duration
	warn       bool
	suppressed int
}

var errColdAuthLimited = errors.New("cold authentication rate limited")

type coldAuthIPContextKey struct{}

type coldAuthLimitedError struct {
	retry  time.Duration
	reason string
}

func (e *coldAuthLimitedError) Error() string { return errColdAuthLimited.Error() }

func (s *Server) coldAuthGateFunc(c *gin.Context) store.ColdAuthGate {
	return func(context.Context) (func(bool), error) { return s.coldAuthGate(c) }
}

func (s *Server) coldAuthGate(c *gin.Context) (func(bool), error) {
	if s == nil || s.coldAuthLimiter == nil {
		return nil, nil
	}
	release, err := s.coldAuthGateForIP(c.Request.Context(), c.ClientIP())
	if err != nil || release == nil {
		return release, err
	}
	enforce := c.GetBool(publicAuthEnforceCtxKey)
	token := c.GetString(publicAuthTokenCtxKey)
	return func(authFailed bool) {
		release(authFailed)
		if authFailed && enforce {
			c.Set(publicAuthFailureCountedKey, true)
			if token != "" {
				s.publicRates.recordNegativeToken(s.currentTime(), token)
			}
		}
	}, nil
}

func (s *Server) effectiveAuthFailureLimit() int {
	if s != nil && s.cfg.PublicRateLimitIPPerMin > 0 {
		return publicAuthFailureLimit(s.cfg.PublicRateLimitIPPerMin)
	}
	return 120
}

func (s *Server) coldAuthGateForIP(ctx context.Context, ip string) (func(bool), error) {
	if s == nil || s.coldAuthLimiter == nil {
		return nil, nil
	}
	now := s.currentTime()
	if v, ok := ctx.Value(coldAuthIPContextKey{}).(time.Time); ok {
		now = v
	}
	failKey := publicRateFingerprint("authfail:" + ip)
	enforceFailLimit := s.cfg.PublicRateLimitMode == "" || s.cfg.PublicRateLimitMode == "enforce"
	failLimit := s.effectiveAuthFailureLimit()
	if enforceFailLimit {
		if retry := s.publicRates.failureRetry(now, failKey, failLimit); retry > 0 {
			return nil, &coldAuthLimitedError{retry: retry, reason: "public_auth_failure"}
		}
	}
	dirty := s.publicRates.failureCount(now, failKey) >= publicCleanIPFailureTolerance
	if dirty {
		if retry := s.coldAuthLimiter.allowAt("cold:"+ip, now); retry > 0 {
			return nil, &coldAuthLimitedError{retry: retry}
		}
	} else if s.coldAuthCleanLimiter != nil {
		if retry := s.coldAuthCleanLimiter.allowAt("cold:"+ip, now); retry > 0 {
			return nil, &coldAuthLimitedError{retry: retry}
		}
	} else if retry := s.coldAuthLimiter.allowAt("cold:"+ip, now); retry > 0 {
		return nil, &coldAuthLimitedError{retry: retry}
	}
	var semRelease func()
	if s.coldAuthSem != nil {
		waitCtx, cancel := context.WithTimeout(ctx, coldAuthSemWaitTimeout)
		defer cancel()
		select {
		case s.coldAuthSem <- struct{}{}:
			semRelease = sync.OnceFunc(func() { <-s.coldAuthSem })
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &coldAuthLimitedError{retry: time.Second}
		}
	}
	checkNow := s.currentTime()
	if v, ok := ctx.Value(coldAuthIPContextKey{}).(time.Time); ok {
		checkNow = v
	}
	var budgetRelease func(func() time.Time, bool) bool
	if enforceFailLimit {
		var retry time.Duration
		budgetRelease, retry = s.publicRates.reserveFailureBudget(checkNow, failKey, failLimit)
		if retry > 0 {
			if semRelease != nil {
				semRelease()
			}
			return nil, &coldAuthLimitedError{retry: retry, reason: "public_auth_failure"}
		}
	}
	// If this IP became dirty while queued for coldAuthSem, also apply the
	// stricter dirty cold-miss limiter so mixed valid cold misses stay bounded.
	if !dirty && s.publicRates.failureCount(checkNow, failKey) >= publicCleanIPFailureTolerance {
		if retry := s.coldAuthLimiter.allowAt("cold:"+ip, checkNow); retry > 0 {
			if budgetRelease != nil {
				budgetRelease(s.currentTime, false)
			}
			if semRelease != nil {
				semRelease()
			}
			return nil, &coldAuthLimitedError{retry: retry}
		}
	}
	return func(authFailed bool) {
		if budgetRelease != nil {
			budgetRelease(s.currentTime, authFailed)
		}
		if semRelease != nil {
			semRelease()
		}
	}, nil
}

func (s *Server) writeColdAuthError(c *gin.Context, err error) bool {
	var limited *coldAuthLimitedError
	if !errors.As(err, &limited) {
		return false
	}
	retry := max(limited.retry, time.Second)
	reason := limited.reason
	if reason == "" {
		reason = "cold_auth"
	}
	c.Header("Retry-After", strconv.FormatInt(retrySeconds(retry), 10))
	c.Header("X-RateLimit-Reason", reason)
	c.Header("Cache-Control", "no-store")
	if c.Writer.Status() < 400 {
		msg := "鉴权请求较多，请稍后重试"
		if reason == "public_auth_failure" {
			msg = "请求过于频繁"
		}
		s.writeAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", msg)
	}
	c.Abort()
	return true
}

// enforcePublicAuthFailureLimit atomically charges an unauthenticated 401
// failure before writing the response. If the per-IP auth failure ceiling has
// already been reached concurrently, it writes 429 public_auth_failure and
// returns true so callers abort instead of emitting an excess 401.
func (s *Server) enforcePublicAuthFailureLimit(c *gin.Context) bool {
	if s == nil || c == nil || !c.GetBool(publicAuthEnforceCtxKey) || c.GetBool(publicAuthFailureCountedKey) {
		return false
	}
	if _, authenticated := c.Get(bindingKey); authenticated {
		return false
	}
	if _, authenticated := c.Get("pool_client"); authenticated {
		return false
	}
	failureKey := c.GetString(publicAuthFailureKeyCtxKey)
	if failureKey == "" {
		return false
	}
	failLimit := c.GetInt(publicAuthFailureLimitCtxKey)
	if failLimit <= 0 {
		failLimit = s.effectiveAuthFailureLimit()
	}
	now := s.currentTime()
	if retry := s.publicRates.tryRecordFailure(now, failureKey, failLimit); retry > 0 {
		seconds := retrySeconds(retry)
		c.Header("Retry-After", strconv.FormatInt(seconds, 10))
		millis := max(int64(1), int64(math.Ceil(float64(retry)/float64(time.Millisecond))))
		c.Header("X-Retry-After-Ms", strconv.FormatInt(millis, 10))
		c.Header("X-RateLimit-Reason", "public_auth_failure")
		c.Header("Cache-Control", "no-store")
		writeErrorEnvelope(c, http.StatusTooManyRequests, "RATE_LIMITED", "请求过于频繁", nil)
		c.Abort()
		return true
	}
	c.Set(publicAuthFailureCountedKey, true)
	if token := c.GetString(publicAuthTokenCtxKey); token != "" {
		s.publicRates.recordNegativeToken(now, token)
	}
	return false
}

func publicRateFingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

// Lock both shards in index order and charge both budgets or neither.
func (l *publicRateLimiter) take(now time.Time, ipKey, credentialKey string, ipRate, ipBurst, keyRate, keyBurst int) publicRateDecision {
	i1, i2 := publicShard(ipKey), publicShard(credentialKey)
	if credentialKey == "" {
		i2 = i1
	}
	if i1 > i2 {
		i1, i2 = i2, i1
	}
	a, b := &l.shards[i1], &l.shards[i2]
	a.mu.Lock()
	if b != a {
		b.mu.Lock()
	}
	defer func() {
		if b != a {
			b.mu.Unlock()
		}
		a.mu.Unlock()
	}()
	bucket := func(key string, rate, burst int) *publicRateBucket {
		sh := &l.shards[publicShard(key)]
		if sh.items == nil {
			sh.items = make(map[string]*list.Element)
		}
		if e := sh.items[key]; e != nil {
			b := e.Value.(*publicRateBucket)
			sh.lru.MoveToFront(e)
			return b
		}
		if len(sh.items) >= publicRateMaxBuckets/64 {
			old := sh.lru.Back()
			delete(sh.items, old.Value.(*publicRateBucket).key)
			sh.lru.Remove(old)
		}
		b := &publicRateBucket{key: key, tokens: float64(burst), at: now}
		sh.items[key] = sh.lru.PushFront(b)
		return b
	}
	ip := bucket(ipKey, ipRate, ipBurst)
	available := func(b *publicRateBucket, rate, burst int) float64 {
		return math.Min(float64(burst), b.tokens+max(0, now.Sub(b.at).Seconds())*float64(rate)/60)
	}
	ipTokens := available(ip, ipRate, ipBurst)
	var credential *publicRateBucket
	var credentialTokens float64
	if credentialKey != "" {
		credential = bucket(credentialKey, keyRate, keyBurst)
		credentialTokens = available(credential, keyRate, keyBurst)
	}
	blocked, rate, dimension := ip, ipRate, "ip"
	blockedTokens := ipTokens
	if ipTokens >= 1 {
		if credential == nil || credentialTokens >= 1 {
			ip.tokens, ip.at = ipTokens-1, maxTime(ip.at, now)
			if credential != nil {
				credential.tokens, credential.at = credentialTokens-1, maxTime(credential.at, now)
			}
			return publicRateDecision{}
		}
		blocked, rate, dimension = credential, keyRate, "api_key"
		blockedTokens = credentialTokens
	}
	retry := time.Duration(math.Ceil((1 - blockedTokens) * 60 / float64(rate) * float64(time.Second)))
	if retry < time.Nanosecond {
		retry = time.Nanosecond
	}
	d := publicRateDecision{dimension: dimension, retry: retry}
	if !blocked.warned || now.Sub(blocked.warnAt) >= 10*time.Second {
		d.warn, d.suppressed = true, blocked.suppressed
		blocked.warnAt, blocked.warned, blocked.suppressed = now, true, 0
	} else {
		blocked.suppressed++
	}
	return d
}

func (l *publicRateLimiter) isNegativeToken(now time.Time, token string) bool {
	key := publicRateFingerprint(token)
	s := &l.negative[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.items[key]
	if ok && !now.Before(until) {
		delete(s.items, key)
		return false
	}
	return ok
}

func (l *publicRateLimiter) recordNegativeToken(now time.Time, token string) {
	key := publicRateFingerprint(token)
	s := &l.negative[publicShard(key)]
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = make(map[string]time.Time)
	}
	const capacity = publicRateMaxBuckets / 64
	if _, exists := s.items[key]; !exists && len(s.items) >= capacity {
		var oldest string
		for k, until := range s.items {
			if !now.Before(until) {
				delete(s.items, k)
			} else if oldest == "" || until.Before(s.items[oldest]) {
				oldest = k
			}
		}
		if len(s.items) >= capacity {
			delete(s.items, oldest)
		}
	}
	s.items[key] = now.Add(2 * time.Second)
}

func uniquePublicQueryToken(r *http.Request) string {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ""
	}
	values := query["token"]
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		return ""
	}
	return values[0]
}

func publicRateCredential(r *http.Request, surface string) string {
	switch surface {
	case "recent_mail":
		token, _, ok := recentMailCredential(r)
		if ok {
			return token
		}
	case "otp", "latest_mail", "pool", "pool_quota", "pool_sandbox", "metrics":
		if len(r.Header.Values("Authorization")) > 0 {
			if surface == "otp" && r.URL.RawQuery != "" {
				values, err := url.ParseQuery(r.URL.RawQuery)
				if err != nil || values.Has("token") {
					return ""
				}
			}
			if token, ok := strictBearerToken(r); ok {
				return token
			}
			return ""
		}
		if surface == "otp" {
			return uniquePublicQueryToken(r)
		}
	case "inbox":
		if r.URL.Path == "/inbox/view" || r.URL.Path == "/api/v1/inbox" {
			values, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil {
				return ""
			}
			if _, queryPresent := values["token"]; queryPresent {
				if r.URL.Path == "/api/v1/inbox" && len(r.Header.Values("Authorization")) > 0 {
					return ""
				}
				return uniquePublicQueryToken(r)
			}
			if len(r.Header.Values("Authorization")) > 0 {
				if token, ok := strictBearerToken(r); ok {
					return token
				}
			}
		}
	case "oauth_token":
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || kind != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" || r.Body == nil {
			return ""
		}
		original := r.Body
		body, readErr := io.ReadAll(io.LimitReader(original, (16<<10)+1))
		r.Body = &publicRateReplayBody{Reader: io.MultiReader(bytes.NewReader(body), &publicRateReadError{err: readErr}, original), Closer: original}
		if readErr != nil || len(body) > 16<<10 {
			return ""
		}
		form, err := url.ParseQuery(string(body))
		if err != nil || len(form["client_id"]) != 1 {
			return ""
		}
		// issueIMAPAccessToken authenticates the trimmed client_id; the limiter
		// must key on the same value or padding creates unlimited buckets.
		return strings.TrimSpace(form.Get("client_id"))
	}
	return ""
}

// plausibleRateCredential keeps malformed or random strings from allocating
// per-credential buckets, which would let a flood evict real clients' budgets.
func plausibleRateCredential(surface, token string) bool {
	if len(token) < 8 || len(token) > 512 || strings.ContainsAny(token, " \t\r\n") {
		return false
	}
	has := func(prefixes ...string) bool {
		for _, prefix := range prefixes {
			if strings.HasPrefix(token, prefix) {
				return true
			}
		}
		return false
	}
	switch surface {
	case "pool", "pool_quota", "pool_sandbox":
		return has("pool_")
	case "oauth_token":
		return has("icl_")
	case "metrics":
		return true
	default:
		return has("icm_", "icp_", "ica_")
	}
}

type publicRateReplayBody struct {
	io.Reader
	io.Closer
}

// Replay transport errors together with the bytes consumed during inspection.
type publicRateReadError struct {
	err error
}

func (r *publicRateReadError) Read([]byte) (int, error) {
	if r.err == nil {
		return 0, io.EOF
	}
	err := r.err
	r.err = nil
	return 0, err
}

func (s *Server) publicRateLimit(surface string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.cfg.PublicRateLimitMode == "off" || publicInboxStaticRequest(c) {
			c.Next()
			return
		}
		now := s.currentTime()
		enforce := s.cfg.PublicRateLimitMode == "enforce"
		client := c.ClientIP()
		failureKey := publicRateFingerprint("authfail:" + client)
		failLimit := publicAuthFailureLimit(s.cfg.PublicRateLimitIPPerMin)
		if enforce {
			c.Set(publicAuthEnforceCtxKey, true)
			c.Set(publicAuthFailureKeyCtxKey, failureKey)
			c.Set(publicAuthFailureLimitCtxKey, failLimit)
		}
		var d publicRateDecision
		if enforce {
			// A client that keeps presenting bad credentials is refused before
			// any database authentication, including on surfaces that normally
			// answer rate-limited reads from the local archive.
			if retry := s.publicRates.failureRetry(now, failureKey, failLimit); retry > 0 {
				logDecision := s.publicRates.take(now, publicRateFingerprint("authfail-log:"+client), "", 6, 1, 6, 1)
				d = publicRateDecision{dimension: "auth_failure", retry: retry, warn: logDecision.dimension == ""}
			}
		}
		credentialKey := ""
		var token string
		if d.dimension == "" {
			ipRate, ipBurst := s.cfg.PublicRateLimitIPPerMin, s.cfg.PublicRateLimitIPBurst
			ipScope := surface
			if raw := publicRateCredential(c.Request, surface); plausibleRateCredential(surface, raw) {
				// OAuth's client_id alone is not a credential; a wrong secret must not block its owner.
				if enforce && surface != "oauth_token" {
					token = raw
					c.Set(publicAuthTokenCtxKey, token)
					if s.publicRates.isNegativeToken(now, token) {
						if retry := s.publicRates.tryRecordFailure(now, failureKey, failLimit); retry > 0 {
							logDecision := s.publicRates.take(now, publicRateFingerprint("authfail-log:"+client), "", 6, 1, 6, 1)
							d = publicRateDecision{dimension: "auth_failure", retry: retry, warn: logDecision.dimension == ""}
						} else {
							c.Set(publicAuthFailureCountedKey, true)
							s.writeAPIError(c, http.StatusUnauthorized, "INVALID_API_KEY", "API Key 无效")
							c.Abort()
							return
						}
					}
				}
				if d.dimension == "" {
					cleanIP := s.publicRates.failureCount(now, failureKey) < publicCleanIPFailureTolerance && ipBurst >= 120
					switch surface {
					case "pool", "pool_quota", "pool_sandbox":
						// Keep the larger IP budget separate from malformed requests.
						// poolAuth charges the authenticated project, not the raw key.
						ipScope += ":project"
						if cleanIP {
							ipRate, ipBurst = max(ipRate*500, 300000), max(ipBurst*100, 12000)
						} else {
							ipRate, ipBurst = max(ipRate*10, 1200), max(ipBurst*10, 200)
						}
					default:
						credentialKey = publicRateFingerprint("cred:" + surface + ":" + raw)
						if cleanIP {
							ipRate, ipBurst = max(ipRate*200, 120000), max(ipBurst*50, 6000)
						}
					}
				}
			}
			if d.dimension == "" {
				d = s.publicRates.take(now, publicRateFingerprint("ip:"+ipScope+":"+client), credentialKey,
					ipRate, ipBurst, s.cfg.PublicRateLimitKeyPerMin, s.cfg.PublicRateLimitKeyBurst)
			}
		}
		if d.dimension == "" {
			s.publicNext(c, enforce, failureKey, token)
			return
		}
		if !enforce {
			seconds := retrySeconds(d.retry)
			c.Header("X-RateLimit-Observe", "would-block")
			c.Header("X-RateLimit-Dimension", d.dimension)
			if d.warn {
				s.logger.Warn("public request rate exceeded", "surface", surface, "dimension", d.dimension, "retry_after_seconds", seconds, "request_id", requestID(c), "suppressed", d.suppressed)
			}
			s.publicNext(c, enforce, failureKey, token)
			return
		}
		if d.dimension != "auth_failure" && publicSilentReadRequest(c) {
			// Read-only pickup surfaces stay available from local archives when
			// their soft budget is exhausted. Authentication failures remain a
			// separate strict 429 path above.
			c.Set("public_silent_rate_limited", true)
			if d.warn {
				reason := "public_ip_rate"
				if d.dimension == "api_key" {
					reason = "public_key_rate"
				}
				s.logSilentPublicRate(c, "enforce_silent", reason, credentialKey, d.retry)
			}
			s.publicNext(c, enforce, failureKey, token)
			return
		}
		seconds := retrySeconds(d.retry)
		c.Header("Retry-After", strconv.FormatInt(seconds, 10))
		millis := int64(math.Ceil(float64(d.retry) / float64(time.Millisecond)))
		if millis < 1 {
			millis = 1
		}
		c.Header("X-Retry-After-Ms", strconv.FormatInt(millis, 10))
		reason := "public_ip_rate"
		switch d.dimension {
		case "api_key":
			reason = "public_key_rate"
		case "auth_failure":
			reason = "public_auth_failure"
		}
		c.Header("X-RateLimit-Reason", reason)
		c.Header("Cache-Control", "no-store")
		if d.warn && d.dimension != "api_key" && d.dimension != "ip" {
			s.logger.Warn("public request refused", "surface", surface, "dimension", d.dimension, "retry_after_seconds", seconds, "request_id", requestID(c), "suppressed", d.suppressed)
		}
		switch {
		case surface == "oauth_token":
			writeOAuthError(c, http.StatusTooManyRequests, "temporarily_unavailable", "请求过于频繁")
		case c.Request.Method == http.MethodHead:
			c.Status(http.StatusTooManyRequests)
		case c.Request.URL.Path == "/inbox/view":
			lang := resolvePublicPageLocale(c.Request)
			title, desc := "访问过于频繁", "请求频率超出限制，请稍后重试。"
			if lang == "en-US" {
				title, desc = "Too Many Requests", "Rate limit exceeded. Please wait a moment and try again."
			}
			c.Data(http.StatusTooManyRequests, "text/html; charset=utf-8", renderPublicInboxErrorHTMLForLang(lang, title, desc, c.Request.URL.RawQuery))
		default:
			s.writeAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "请求过于频繁")
		}
		c.Abort()
	}
}

func retrySeconds(retry time.Duration) int64 {
	seconds := int64(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// publicNext runs the rest of the chain and then charges a failure to the
// client when it presented credentials that did not authenticate.
func (s *Server) publicNext(c *gin.Context, enforce bool, failureKey, token string) {
	c.Next()
	if !enforce || c.Writer.Status() != http.StatusUnauthorized {
		return
	}
	if _, authenticated := c.Get(bindingKey); authenticated {
		return
	}
	if _, authenticated := c.Get("pool_client"); authenticated {
		return
	}
	now := s.currentTime()
	if token != "" {
		s.publicRates.recordNegativeToken(now, token)
	}
	if !c.GetBool(publicAuthFailureCountedKey) {
		s.publicRates.recordFailure(now, failureKey)
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func publicSilentReadRequest(c *gin.Context) bool {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		return false
	}
	switch c.FullPath() {
	case "/api/v1/otp", "/api/v1/inbox", "/inbox/view", "/api/v1/mail/latest", "/api/v1/pool/leases/:leaseID/code":
		return true
	}
	return false
}

func publicInboxStaticRequest(c *gin.Context) bool {
	return (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) &&
		(c.Request.URL.Path == "/inbox/view.js" || strings.HasPrefix(c.Request.URL.Path, "/inbox/assets/"))
}

func publicSilentRateLimited(c *gin.Context) bool {
	return c.GetBool("public_silent_rate_limited")
}

func (s *Server) logSilentPublicRate(c *gin.Context, mode, reason, keyHash string, retry time.Duration) {
	s.logger.Warn("public pickup served from archive", "mode", mode, "reason", reason,
		"route", c.FullPath(), "client_ip", c.ClientIP(), "key_hash", keyHash,
		"retry_after_ms", max(1, retry.Milliseconds()))
}

func (s *Server) markSilentPickupRateLimit(c *gin.Context, reason string, retry time.Duration) bool {
	if reason == "mailbox_rate" {
		if !s.sharedMailboxReceiver {
			return false
		}
	} else if s.cfg.PublicRateLimitMode != "enforce" || !publicSilentReadRequest(c) ||
		(reason != "mailbox_cooldown" && reason != "global_rate") {
		return false
	}
	c.Set("public_silent_rate_limited", true)
	if s.logger == nil {
		return true
	}
	// Reuse the bounded limiter only for sampled logging, never for admission.
	now := s.now()
	keyHash := publicRateFingerprint(publicRateCredential(c.Request, "otp"))
	d := s.publicRates.take(now, publicRateFingerprint("silent-log:"+c.FullPath()+":"+c.ClientIP()+":"+keyHash), "", 6, 1, 6, 1)
	if d.dimension == "" {
		s.logSilentPublicRate(c, "silent_stale_fallback", reason, keyHash, retry)
	}
	return true
}
