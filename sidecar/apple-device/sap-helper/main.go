package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"sidecar-sap-helper/internal/sap"
)

const (
	defaultMaxSigners      = 8
	hardMaxSigners         = 32
	defaultMaxRouteClients = 32
	signerIdleTTL          = 10 * time.Minute
	signerSweepInterval    = 60 * time.Second
	maxBodyBytes           = 512 * 1024
)

func configuredMaxSigners() int {
	raw := strings.TrimSpace(os.Getenv("SIDECAR_SAP_MAX_SIGNERS_PER_WORKER"))
	if raw == "" {
		return defaultMaxSigners
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return defaultMaxSigners
	}
	if n > hardMaxSigners {
		return hardMaxSigners
	}
	return n
}

type cachedEntry struct {
	key      string
	signer   sap.ActionSigner
	lastUsed time.Time
}

type signerFactory func(ctx context.Context, cfg sap.Config) (sap.ActionSigner, error)

type sapRoute struct {
	proxy  string
	client *http.Client
}

type signerPool struct {
	mu          sync.Mutex
	cond        *sync.Cond
	maxSigners  int
	maxRoutes   int
	idleTTL     time.Duration
	nowFn       func() time.Time
	newSignerFn signerFactory

	idle      []*cachedEntry
	routes    []sapRoute
	creating  int
	inUse     int
	closing   int
	peakTotal int
	closed    bool

	stopOnce       sync.Once
	stopCh         chan struct{}
	sweepWG        sync.WaitGroup
	janitorStarted bool
}

func newSignerPool(maxSigners int, idleTTL time.Duration) *signerPool {
	if maxSigners < 1 {
		maxSigners = defaultMaxSigners
	}
	if maxSigners > hardMaxSigners {
		maxSigners = hardMaxSigners
	}
	if idleTTL <= 0 {
		idleTTL = signerIdleTTL
	}
	maxRoutes := defaultMaxRouteClients
	if maxSigners > maxRoutes {
		maxRoutes = maxSigners
	}
	p := &signerPool{
		maxSigners:  maxSigners,
		maxRoutes:   maxRoutes,
		idleTTL:     idleTTL,
		nowFn:       time.Now,
		newSignerFn: sap.NewSigner,
		stopCh:      make(chan struct{}),
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *signerPool) startJanitor(interval time.Duration) {
	if interval <= 0 {
		interval = signerSweepInterval
	}
	p.mu.Lock()
	if p.closed || p.janitorStarted {
		p.mu.Unlock()
		return
	}
	p.janitorStarted = true
	p.sweepWG.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.sweepWG.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case <-ticker.C:
				p.evictExpired()
			}
		}
	}()
}

func (p *signerPool) totalLocked() int {
	return p.creating + len(p.idle) + p.inUse + p.closing
}

func (p *signerPool) recordLocked() {
	if total := p.totalLocked(); total > p.peakTotal {
		p.peakTotal = total
	}
}

func (p *signerPool) stats() (creating, idle, inUse, closing, peak int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.creating, len(p.idle), p.inUse, p.closing, p.peakTotal
}

func (p *signerPool) closeTracked(signers []sap.ActionSigner) {
	for _, s := range signers {
		if s != nil {
			_ = s.Close()
		}
		p.mu.Lock()
		p.closing--
		p.cond.Broadcast()
		p.mu.Unlock()
	}
}

func (p *signerPool) evictExpired() int {
	now := p.nowFn()
	var expired []sap.ActionSigner
	p.mu.Lock()
	kept := p.idle[:0]
	for _, entry := range p.idle {
		if now.Sub(entry.lastUsed) >= p.idleTTL {
			p.closing++
			expired = append(expired, entry.signer)
			continue
		}
		kept = append(kept, entry)
	}
	clear(p.idle[len(kept):])
	p.idle = kept
	p.recordLocked()
	p.mu.Unlock()
	p.closeTracked(expired)
	return len(expired)
}

func (p *signerPool) checkout(key string) sap.ActionSigner {
	now := p.nowFn()
	var expired []sap.ActionSigner
	var found sap.ActionSigner

	p.mu.Lock()
	if !p.closed {
		kept := p.idle[:0]
		matchIdx := -1
		for _, entry := range p.idle {
			if now.Sub(entry.lastUsed) >= p.idleTTL {
				p.closing++
				expired = append(expired, entry.signer)
				continue
			}
			if entry.key == key {
				matchIdx = len(kept)
			}
			kept = append(kept, entry)
		}
		if matchIdx >= 0 {
			found = kept[matchIdx].signer
			kept = append(kept[:matchIdx], kept[matchIdx+1:]...)
			p.inUse++
		}
		clear(p.idle[len(kept):])
		p.idle = kept
		p.recordLocked()
	}
	p.mu.Unlock()

	p.closeTracked(expired)
	return found
}

func (p *signerPool) checkin(key string, signer sap.ActionSigner) {
	now := p.nowFn()
	var toClose []sap.ActionSigner

	p.mu.Lock()
	p.inUse--
	if p.closed {
		p.closing++
		toClose = append(toClose, signer)
	} else {
		kept := p.idle[:0]
		for _, entry := range p.idle {
			if now.Sub(entry.lastUsed) >= p.idleTTL || entry.key == key {
				p.closing++
				toClose = append(toClose, entry.signer)
				continue
			}
			kept = append(kept, entry)
		}
		clear(p.idle[len(kept):])
		p.idle = append(kept, &cachedEntry{key: key, signer: signer, lastUsed: now})
		p.recordLocked()
		p.cond.Broadcast()
	}
	p.mu.Unlock()

	p.closeTracked(toClose)
}

func (p *signerPool) discardInUse(signer sap.ActionSigner) {
	p.mu.Lock()
	p.inUse--
	p.closing++
	p.recordLocked()
	p.mu.Unlock()
	p.closeTracked([]sap.ActionSigner{signer})
}

func (p *signerPool) acquireCreateSlot(ctx context.Context) error {
	stopWake := context.AfterFunc(ctx, func() {
		p.mu.Lock()
		p.cond.Broadcast()
		p.mu.Unlock()
	})
	defer stopWake()

	p.mu.Lock()
	for {
		if p.closed {
			p.mu.Unlock()
			return errors.New("sap_pool_closed")
		}
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return errors.New("sap_setup_timeout")
		}
		if p.totalLocked() < p.maxSigners {
			p.creating++
			p.recordLocked()
			p.mu.Unlock()
			return nil
		}
		if len(p.idle) > 0 {
			now := p.nowFn()
			victimIdx := 0
			for i, entry := range p.idle {
				if now.Sub(entry.lastUsed) >= p.idleTTL {
					victimIdx = i
					break
				}
			}
			victim := p.idle[victimIdx].signer
			p.idle = append(p.idle[:victimIdx], p.idle[victimIdx+1:]...)
			clear(p.idle[len(p.idle):cap(p.idle)])
			p.closing++
			p.recordLocked()
			p.mu.Unlock()

			if victim != nil {
				_ = victim.Close()
			}

			p.mu.Lock()
			p.closing--
			p.cond.Broadcast()
			continue
		}
		p.cond.Wait()
	}
}

func (p *signerPool) abortCreate() {
	p.mu.Lock()
	p.creating--
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *signerPool) promoteCreateToInUse(signer sap.ActionSigner) bool {
	p.mu.Lock()
	p.creating--
	if p.closed {
		p.closing++
		p.recordLocked()
		p.mu.Unlock()
		p.closeTracked([]sap.ActionSigner{signer})
		return false
	}
	p.inUse++
	p.recordLocked()
	p.mu.Unlock()
	return true
}

func (p *signerPool) closeAll() {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		close(p.stopCh)
		p.cond.Broadcast()
		p.mu.Unlock()
		p.drain()
	})
}

func (p *signerPool) drain() {
	p.sweepWG.Wait()

	var all []sap.ActionSigner
	p.mu.Lock()
	for _, entry := range p.idle {
		p.closing++
		all = append(all, entry.signer)
	}
	p.idle = nil
	p.recordLocked()
	p.cond.Broadcast()
	p.mu.Unlock()

	p.closeTracked(all)

	p.mu.Lock()
	for p.creating+p.inUse+p.closing > 0 {
		p.cond.Wait()
	}
	routes := p.routes
	p.routes = nil
	p.mu.Unlock()
	for _, route := range routes {
		route.client.CloseIdleConnections()
	}
}

// Only certificate and setup traffic uses these cookie-free clients. Each
// setup carries its own context deadline, independent of the cached route.
func (p *signerPool) setupClient(rawProxy string) (*http.Client, error) {
	key := strings.TrimSpace(rawProxy)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("sap_pool_closed")
	}
	for i, route := range p.routes {
		if route.proxy == key {
			copy(p.routes[i:], p.routes[i+1:])
			p.routes[len(p.routes)-1] = route
			p.mu.Unlock()
			return route.client, nil
		}
	}
	client, err := buildHTTPClient(key, 45*time.Second)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	var retired *http.Client
	routeLimit := p.maxRoutes
	if routeLimit < 1 {
		routeLimit = defaultMaxRouteClients
	}
	if len(p.routes) >= routeLimit {
		retired = p.routes[0].client
		p.routes[0] = sapRoute{}
		p.routes = p.routes[1:]
	}
	p.routes = append(p.routes, sapRoute{key, client})
	p.mu.Unlock()
	if retired != nil {
		retired.CloseIdleConnections()
	}
	return client, nil
}

func allowedSAPHost(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return errors.New("unsupported_sap_endpoint")
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".apple.com") && !strings.HasSuffix(host, ".mzstatic.com") {
		return errors.New("unsupported_sap_endpoint")
	}
	return nil
}

func buildHTTPClient(rawProxy string, timeout time.Duration) (*http.Client, error) {
	client, err := sap.NewHTTPClient(rawProxy, timeout, func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 {
			return errors.New("too_many_sap_redirects")
		}
		return allowedSAPHost(req.URL.String())
	})
	if err != nil {
		return nil, errors.New("unsupported_store_proxy")
	}
	return client, nil
}

type rpcRequest struct {
	ID            int64  `json:"id"`
	Op            string `json:"op,omitempty"`
	HardwareHex   string `json:"hardware_hex"`
	SetupURL      string `json:"setup_url"`
	CertURL       string `json:"cert_url"`
	Version       uint32 `json:"version"`
	BodyB64       string `json:"body_b64"`
	ProxyURL      string `json:"proxy_url"`
	ProxyCacheKey string `json:"proxy_cache_key,omitempty"`
	UserAgent     string `json:"user_agent,omitempty"`
	OSVersion     string `json:"os_version,omitempty"`
	TimeoutMS     int64  `json:"timeout_ms"`
}

type rpcResponse struct {
	ID           int64  `json:"id,omitempty"`
	Ready        bool   `json:"ready,omitempty"`
	OK           bool   `json:"ok,omitempty"`
	SignatureB64 string `json:"signature_b64,omitempty"`
	Error        string `json:"error,omitempty"`
}

func writeJSON(w *bufio.Writer, resp rpcResponse) {
	raw, _ := json.Marshal(resp)
	_, _ = w.Write(raw)
	_ = w.WriteByte('\n')
	_ = w.Flush()
}

func handleSign(pool *signerPool, req rpcRequest) (string, error) {
	return handleSignContext(context.Background(), pool, req)
}

func handleSignContext(parentCtx context.Context, pool *signerPool, req rpcRequest) (string, error) {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	hwHex := strings.ToUpper(strings.TrimSpace(req.HardwareHex))
	hw, err := hex.DecodeString(hwHex)
	if err != nil || len(hw) != 6 {
		return "", errors.New("invalid_sap_hardware")
	}
	if req.Version == 0 {
		req.Version = 200
	}
	if req.Version != 200 {
		return "", errors.New("unsupported_sap_version")
	}
	if err := allowedSAPHost(req.SetupURL); err != nil {
		return "", err
	}
	if err := allowedSAPHost(req.CertURL); err != nil {
		return "", err
	}
	body, err := base64.StdEncoding.DecodeString(req.BodyB64)
	if err != nil || len(body) == 0 || len(body) > maxBodyBytes {
		return "", errors.New("invalid_sap_body")
	}
	defer clear(body)

	timeout := 25 * time.Second
	if req.TimeoutMS > 0 {
		timeout = time.Duration(max(100, min(req.TimeoutMS, 45000))) * time.Millisecond
	}

	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	effectiveUA := sap.ResolveUserAgent(req.UserAgent, req.OSVersion)
	proxyKey := strings.TrimSpace(req.ProxyCacheKey)
	if proxyKey == "" {
		proxyKey = strings.TrimSpace(req.ProxyURL)
	}
	keyBytes, _ := json.Marshal([]any{hwHex, req.SetupURL, req.CertURL, req.Version, proxyKey, effectiveUA})
	key := string(keyBytes)
	if cached := pool.checkout(key); cached != nil {
		sig, signErr := cached.Sign(ctx, body)
		if signErr == nil && len(sig) > 0 {
			pool.checkin(key, cached)
			return base64.StdEncoding.EncodeToString(sig), nil
		}
		pool.discardInUse(cached)
		if errors.Is(signErr, context.DeadlineExceeded) || errors.Is(signErr, context.Canceled) || ctx.Err() != nil {
			if parentCtx.Err() != nil {
				return "", errors.New("sap_pool_closed")
			}
			return "", errors.New("sap_sign_timeout")
		}
	}

	if err := pool.acquireCreateSlot(ctx); err != nil {
		return "", err
	}
	httpClient, err := pool.setupClient(req.ProxyURL)
	if err != nil {
		pool.abortCreate()
		return "", err
	}

	signer, err := pool.newSignerFn(ctx, sap.Config{
		SetupURL:       req.SetupURL,
		CertificateURL: req.CertURL,
		Version:        req.Version,
		HardwareID:     hw,
		HTTPClient:     httpClient,
		UserAgent:      req.UserAgent,
		OSVersion:      req.OSVersion,
	})
	if err != nil {
		if signer != nil {
			_ = signer.Close()
		}
		pool.abortCreate()
		if parentCtx.Err() != nil {
			return "", errors.New("sap_pool_closed")
		}
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return "", errors.New("sap_setup_timeout")
		}
		return "", errors.New("sap_setup_failed")
	}
	if signer == nil {
		pool.abortCreate()
		return "", errors.New("sap_setup_failed")
	}
	if !pool.promoteCreateToInUse(signer) {
		return "", errors.New("sap_pool_closed")
	}

	sig, err := signer.Sign(ctx, body)
	if err != nil || len(sig) == 0 {
		pool.discardInUse(signer)
		if parentCtx.Err() != nil {
			return "", errors.New("sap_pool_closed")
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return "", errors.New("sap_sign_timeout")
		}
		return "", errors.New("sap_sign_failed")
	}
	pool.checkin(key, signer)
	return base64.StdEncoding.EncodeToString(sig), nil
}

func serveRPC(in io.Reader, outWriter io.Writer, pool *signerPool) {
	out := bufio.NewWriterSize(outWriter, 32768)
	var writeMu sync.Mutex
	reply := func(resp rpcResponse) {
		writeMu.Lock()
		defer writeMu.Unlock()
		writeJSON(out, resp)
	}
	reply(rpcResponse{Ready: true})

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	slots := make(chan struct{}, pool.maxSigners)
	pendingLimit := max(pool.maxSigners*4, 32)
	pending := make(chan struct{}, pendingLimit)

	var jobs sync.WaitGroup
	defer jobs.Wait()

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		var req rpcRequest
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			reply(rpcResponse{OK: false, Error: "invalid_json"})
			continue
		}
		if req.Op == "shutdown" {
			cancelRun()
			jobs.Wait()
			reply(rpcResponse{ID: req.ID, OK: true})
			return
		}
		select {
		case pending <- struct{}{}:
		default:
			reply(rpcResponse{ID: req.ID, Error: "sap_worker_busy"})
			continue
		}
		jobs.Add(1)
		go func(req rpcRequest) {
			defer jobs.Done()
			defer func() { <-pending }()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-runCtx.Done():
				reply(rpcResponse{ID: req.ID, Error: "sap_pool_closed"})
				return
			}
			sigB64, err := handleSignContext(runCtx, pool, req)
			if err != nil {
				reply(rpcResponse{ID: req.ID, Error: err.Error()})
				return
			}
			reply(rpcResponse{ID: req.ID, OK: true, SignatureB64: sigB64})
		}(req)
	}
	if err := scanner.Err(); err != nil {
		reply(rpcResponse{OK: false, Error: "invalid_input_stream"})
	}
	cancelRun()
}

func main() {
	pool := newSignerPool(configuredMaxSigners(), signerIdleTTL)
	pool.startJanitor(signerSweepInterval)
	defer pool.closeAll()
	serveRPC(os.Stdin, os.Stdout, pool)
}
