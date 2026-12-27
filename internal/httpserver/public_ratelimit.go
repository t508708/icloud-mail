package httpserver

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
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
	mu    sync.Mutex
	items map[string]*list.Element
	lru   list.List

	failMu   sync.Mutex
	failures map[string]publicFailureWindow
}

// publicFailureWindow counts credential failures from one client IP. Failures
// are the only requests that must never fall back to a silent archive read.
type publicFailureWindow struct {
	count   int
	resetAt time.Time
}

const (
	publicFailureMaxKeys = 8192
	publicFailureWindowD = time.Minute
	// A hard per-IP budget bounds database authentication work even when the
	// soft limiter downgrades pickup reads to silent archive responses.
	publicHardIPMultiplier = 5
)

// publicAuthFailureLimit is the number of failed credential attempts one IP may
// make per minute before every public surface answers 429.
func publicAuthFailureLimit(ipPerMin int) int {
	return min(120, max(60, ipPerMin/2))
}

func (l *publicRateLimiter) failureRetry(now time.Time, key string, limit int) time.Duration {
	l.failMu.Lock()
	defer l.failMu.Unlock()
	window, ok := l.failures[key]
	if !ok || !now.Before(window.resetAt) || window.count < limit {
		return 0
	}
	return max(window.resetAt.Sub(now), time.Millisecond)
}

func (l *publicRateLimiter) recordFailure(now time.Time, key string) {
	l.failMu.Lock()
	defer l.failMu.Unlock()
	if l.failures == nil {
		l.failures = make(map[string]publicFailureWindow)
	}
	window, ok := l.failures[key]
	if !ok || !now.Before(window.resetAt) {
		if !ok && len(l.failures) >= publicFailureMaxKeys {
			for k, w := range l.failures {
				if !now.Before(w.resetAt) {
					delete(l.failures, k)
				}
			}
			if len(l.failures) >= publicFailureMaxKeys {
				// Keep the busiest offenders; drop the least active entry.
				var weakest string
				weakestCount := int(^uint(0) >> 1)
				for k, w := range l.failures {
					if w.count < weakestCount {
						weakest, weakestCount = k, w.count
					}
				}
				delete(l.failures, weakest)
			}
		}
		window = publicFailureWindow{resetAt: now.Add(publicFailureWindowD)}
	}
	window.count++
	l.failures[key] = window
}

type publicRateDecision struct {
	dimension  string
	retry      time.Duration
	warn       bool
	suppressed int
}

func publicRateFingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}

// Both budgets are inspected under one lock and charged only together.
func (l *publicRateLimiter) take(now time.Time, ipKey, credentialKey string, ipRate, ipBurst, keyRate, keyBurst int) publicRateDecision {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.items == nil {
		l.items = make(map[string]*list.Element)
	}
	bucket := func(key string, rate, burst int) *publicRateBucket {
		if e := l.items[key]; e != nil {
			b := e.Value.(*publicRateBucket)
			l.lru.MoveToFront(e)
			return b
		}
		if len(l.items) >= publicRateMaxBuckets {
			old := l.lru.Back()
			delete(l.items, old.Value.(*publicRateBucket).key)
			l.lru.Remove(old)
		}
		b := &publicRateBucket{key: key, tokens: float64(burst), at: now}
		l.items[key] = l.lru.PushFront(b)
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
		now := time.Now()
		if s.now != nil {
			now = s.now()
		}
		enforce := s.cfg.PublicRateLimitMode == "enforce"
		client := c.ClientIP()
		failureKey := publicRateFingerprint("authfail:" + client)
		var d publicRateDecision
		if enforce {
			// A client that keeps presenting bad credentials is refused before
			// any database authentication, including on surfaces that normally
			// answer rate-limited reads from the local archive.
			if retry := s.publicRates.failureRetry(now, failureKey, publicAuthFailureLimit(s.cfg.PublicRateLimitIPPerMin)); retry > 0 {
				logDecision := s.publicRates.take(now, publicRateFingerprint("authfail-log:"+client), "", 6, 1, 6, 1)
				d = publicRateDecision{dimension: "auth_failure", retry: retry, warn: logDecision.dimension == ""}
			}
		}
		credentialKey := ""
		if d.dimension == "" {
			ipRate, ipBurst := s.cfg.PublicRateLimitIPPerMin, s.cfg.PublicRateLimitIPBurst
			ipScope := surface
			if token := publicRateCredential(c.Request, surface); token != "" && plausibleRateCredential(surface, token) {
				switch surface {
				case "pool", "pool_quota", "pool_sandbox":
					// Keep the larger IP budget separate from malformed requests.
					// poolAuth charges the authenticated project, not the raw key.
					ipScope += ":project"
					ipRate, ipBurst = max(ipRate*10, 1200), max(ipBurst*10, 200)
				default:
					credentialKey = publicRateFingerprint("cred:" + surface + ":" + token)
				}
			}
			d = s.publicRates.take(now, publicRateFingerprint("ip:"+ipScope+":"+client), credentialKey,
				ipRate, ipBurst, s.cfg.PublicRateLimitKeyPerMin, s.cfg.PublicRateLimitKeyBurst)
		}
		if d.dimension == "" {
			s.publicNext(c, now, enforce, failureKey)
			return
		}
		if !enforce {
			seconds := retrySeconds(d.retry)
			c.Header("X-RateLimit-Observe", "would-block")
			c.Header("X-RateLimit-Dimension", d.dimension)
			if d.warn {
				s.logger.Warn("public request rate exceeded", "surface", surface, "dimension", d.dimension, "retry_after_seconds", seconds, "request_id", requestID(c), "suppressed", d.suppressed)
			}
			s.publicNext(c, now, enforce, failureKey)
			return
		}
		if d.dimension != "auth_failure" && publicSilentReadRequest(c) {
			// Soft-limited pickup reads are served from the archive, but they
			// still pass through authentication, so they draw on a larger hard
			// per-IP budget. Past that the client gets an explicit 429.
			hard := s.publicRates.take(now, publicRateFingerprint("iphard:"+surface+":"+client), "",
				s.cfg.PublicRateLimitIPPerMin*publicHardIPMultiplier, s.cfg.PublicRateLimitIPBurst*publicHardIPMultiplier,
				s.cfg.PublicRateLimitIPPerMin*publicHardIPMultiplier, s.cfg.PublicRateLimitIPBurst*publicHardIPMultiplier)
			if hard.dimension == "" {
				c.Set("public_silent_rate_limited", true)
				if d.warn {
					reason := "public_ip_rate"
					if d.dimension == "api_key" {
						reason = "public_key_rate"
					}
					s.logSilentPublicRate(c, "enforce_silent", reason, credentialKey, d.retry)
				}
				s.publicNext(c, now, enforce, failureKey)
				return
			}
			d = publicRateDecision{dimension: "ip_hard", retry: hard.retry, warn: hard.warn, suppressed: hard.suppressed}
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
func (s *Server) publicNext(c *gin.Context, now time.Time, enforce bool, failureKey string) {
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
	s.publicRates.recordFailure(now, failureKey)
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
	if s.cfg.PublicRateLimitMode != "enforce" || !publicSilentReadRequest(c) ||
		(reason != "mailbox_rate" && reason != "mailbox_cooldown" && reason != "global_rate") {
		return false
	}
	c.Set("public_silent_rate_limited", true)
	// Reuse the bounded limiter only for sampled logging, never for admission.
	now := s.now()
	keyHash := publicRateFingerprint(publicRateCredential(c.Request, "otp"))
	d := s.publicRates.take(now, publicRateFingerprint("silent-log:"+c.FullPath()+":"+c.ClientIP()+":"+keyHash), "", 6, 1, 6, 1)
	if d.dimension == "" {
		s.logSilentPublicRate(c, "silent_stale_fallback", reason, keyHash, retry)
	}
	return true
}
