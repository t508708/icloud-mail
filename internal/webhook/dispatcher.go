package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/store"
)

var (
	ErrInvalidWebhookURL     = errors.New("invalid webhook URL")
	ErrBlockedWebhookAddress = errors.New("webhook target resolves to a blocked or non-public IP address")
)

const (
	defaultPollInterval     = 2 * time.Second
	defaultIdlePollInterval = 5 * time.Minute
	minDynamicWakeDelay     = 100 * time.Millisecond
	defaultBatchSize        = 8
	defaultConcurrency      = 4
	defaultMaxAttempts      = 4
	requestTimeout          = 10 * time.Second
	maxResponseBytes        = 4096
)

var additionalBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "This network" (RFC 1122)
	netip.MustParsePrefix("100.64.0.0/10"),   // Carrier-grade NAT
	netip.MustParsePrefix("169.254.0.0/16"),  // Link-local / cloud metadata
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved
	netip.MustParsePrefix("fc00::/7"),        // Unique local IPv6
	netip.MustParsePrefix("fe80::/10"),       // Link-local IPv6
}

var (
	nat64WellKnownPrefix = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalPrefix     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFourPrefix      = netip.MustParsePrefix("2002::/16")
	teredoPrefix         = netip.MustParsePrefix("2001::/32")
)

func isBlockedPlainIP(u netip.Addr) bool {
	if !u.IsValid() || u.IsLoopback() || u.IsPrivate() || u.IsLinkLocalUnicast() || u.IsLinkLocalMulticast() ||
		u.IsMulticast() || u.IsUnspecified() {
		return true
	}
	for _, prefix := range additionalBlockedPrefixes {
		if prefix.Contains(u) {
			return true
		}
	}
	return false
}

func IsBlockedIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	u := addr.Unmap()
	if isBlockedPlainIP(u) {
		return true
	}
	if !u.Is6() {
		return false
	}
	b := u.As16()
	switch {
	case nat64WellKnownPrefix.Contains(u):
		return isBlockedPlainIP(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	case nat64LocalPrefix.Contains(u):
		switch {
		case [6]byte(b[10:16]) == [6]byte{}:
			return isBlockedPlainIP(netip.AddrFrom4([4]byte{b[6], b[7], b[8], b[9]}))
		case b[8] == 0 && [4]byte(b[12:16]) == [4]byte{}:
			return isBlockedPlainIP(netip.AddrFrom4([4]byte{b[7], b[9], b[10], b[11]}))
		case b[8] == 0 && [3]byte(b[13:16]) == [3]byte{}:
			return isBlockedPlainIP(netip.AddrFrom4([4]byte{b[9], b[10], b[11], b[12]}))
		default:
			if isBlockedPlainIP(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) {
				return true
			}
			if b[6] != 0 && isBlockedPlainIP(netip.AddrFrom4([4]byte{b[6], b[7], b[8], b[9]})) {
				return true
			}
			return false
		}
	case sixToFourPrefix.Contains(u):
		return isBlockedPlainIP(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	case teredoPrefix.Contains(u):
		serverV4 := netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]})
		clientV4 := netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]})
		return isBlockedPlainIP(serverV4) || isBlockedPlainIP(clientV4)
	}
	return false
}

// ValidateTargetURL enforces HTTPS, allowed ports (443/8443), no userinfo, and public host/IP rules.
func ValidateTargetURL(raw string, allowInsecureTest bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 1024 {
		return nil, ErrInvalidWebhookURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.Fragment != "" {
		return nil, ErrInvalidWebhookURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && !(allowInsecureTest && scheme == "http") {
		return nil, ErrInvalidWebhookURL
	}
	host := parsed.Hostname()
	if host == "" || strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".internal") || strings.HasSuffix(strings.ToLower(host), ".local") {
		if !allowInsecureTest {
			return nil, ErrBlockedWebhookAddress
		}
	}
	portStr := parsed.Port()
	if portStr != "" {
		port, pErr := strconv.Atoi(portStr)
		if pErr != nil || port < 1 || port > 65535 {
			return nil, ErrInvalidWebhookURL
		}
		if !allowInsecureTest && port != 443 && port != 8443 {
			return nil, ErrInvalidWebhookURL
		}
	}
	if addr, ipErr := netip.ParseAddr(host); ipErr == nil {
		if !allowInsecureTest && IsBlockedIP(addr) {
			return nil, ErrBlockedWebhookAddress
		}
	}
	return parsed, nil
}

// SignPayload signs the timestamp, a dot, and the exact request body bytes.
func SignPayload(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

type OutboxRepository interface {
	ClaimDueWebhookDeliveries(ctx context.Context, batchSize int) ([]store.PoolWebhookPayloadSource, error)
	VerifyWebhookStillAuthorized(ctx context.Context, del store.PoolWebhookDelivery) (bool, string, error)
	CancelWebhookDelivery(ctx context.Context, id int64, claimToken, reason string) error
	CompleteWebhookDelivery(ctx context.Context, id int64, claimToken string, delivered bool, httpStatus int, lastErr string, retryDelay time.Duration, maxAttempts int) error
}

func (d *Dispatcher) recordJourney(del store.PoolWebhookDelivery, delivered bool, status int) {
	repo, ok := d.repo.(interface {
		RecordMailJourneyWebhook(store.PoolWebhookDelivery, bool, time.Time)
	})
	if !ok {
		return
	}
	del.HTTPStatus = status
	repo.RecordMailJourneyWebhook(del, delivered, time.Now().UTC())
}

type Config struct {
	Logger              *slog.Logger
	DecryptClientSecret func(clientID, ciphertext string) (string, error)
	DecryptSecret       func(ciphertext string) (string, error)
	Resolver            func(ctx context.Context, host string) ([]netip.Addr, error)
	Transport           http.RoundTripper
	AllowInsecureTest   bool
	PollInterval        time.Duration
}

type Dispatcher struct {
	repo                OutboxRepository
	logger              *slog.Logger
	decryptClientSecret func(string, string) (string, error)
	decryptSecret       func(string) (string, error)
	client              *http.Client
	allowInsecureTest   bool
	pollInterval        time.Duration
	customPollInterval  bool
	idlePollInterval    time.Duration
	wakeCh              chan struct{}
	stopOnce            sync.Once
	lifecycleMu         sync.Mutex
	stopped             bool
	cancel              context.CancelFunc
	stopContext         context.Context
	stopCancel          context.CancelFunc
	wg                  sync.WaitGroup
	sendSlots           chan struct{}
}

func NewDispatcher(repo OutboxRepository, cfg Config) *Dispatcher {
	customPoll := cfg.PollInterval > 0
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = defaultPollInterval
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	transport := cfg.Transport
	if transport == nil {
		dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 15 * time.Second}
		transport = &http.Transport{
			Proxy: nil, // Never route customer webhooks through internal system env proxies
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			MaxIdleConns:          16,
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 8 * time.Second,
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(address)
				if err != nil {
					return nil, err
				}
				if !cfg.AllowInsecureTest && port != "443" && port != "8443" {
					return nil, ErrBlockedWebhookAddress
				}
				addrs, err := resolver(ctx, host)
				if err != nil || len(addrs) == 0 {
					return nil, fmt.Errorf("resolve webhook host: %w", err)
				}
				for _, addr := range addrs {
					if !cfg.AllowInsecureTest && IsBlockedIP(addr) {
						return nil, ErrBlockedWebhookAddress
					}
				}
				// Pin connection to validated IP literals to defeat DNS rebinding TOCTOU,
				// falling back across candidate addresses (e.g. dual-stack without IPv6).
				var lastErr error
				for _, addr := range addrs {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					pinned := net.JoinHostPort(addr.Unmap().String(), port)
					conn, dialErr := dialer.DialContext(ctx, network, pinned)
					if dialErr == nil {
						return conn, nil
					}
					lastErr = dialErr
				}
				return nil, lastErr
			},
		}
	}
	stopContext, stopCancel := context.WithCancel(context.Background())
	return &Dispatcher{
		repo:                repo,
		logger:              cfg.Logger,
		decryptClientSecret: cfg.DecryptClientSecret,
		decryptSecret:       cfg.DecryptSecret,
		allowInsecureTest:   cfg.AllowInsecureTest,
		pollInterval:        poll,
		customPollInterval:  customPoll,
		idlePollInterval:    defaultIdlePollInterval,
		wakeCh:              make(chan struct{}, 1),
		sendSlots:           make(chan struct{}, defaultConcurrency),
		stopContext:         stopContext,
		stopCancel:          stopCancel,
		client: &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (d *Dispatcher) Start(parent context.Context) {
	if d == nil || d.repo == nil {
		return
	}
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	if d.stopped || d.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	d.wg.Add(1)
	go d.run(ctx)
}

func webhookHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
}

// popFair gives available capacity to the least occupied hostname, then client.
func popFair(queue *[]store.PoolWebhookPayloadSource, hosts, clients map[string]int) store.PoolWebhookPayloadSource {
	items := *queue
	best := 0
	for i := 1; i < len(items); i++ {
		a, b := items[i].Delivery, items[best].Delivery
		ah, bh := hosts[webhookHost(a.WebhookURL)], hosts[webhookHost(b.WebhookURL)]
		if ah < bh || (ah == bh && clients[a.ClientID] < clients[b.ClientID]) {
			best = i
		}
	}
	item := items[best]
	copy(items[best:], items[best+1:])
	items[len(items)-1] = store.PoolWebhookPayloadSource{}
	*queue = items[:len(items)-1]
	return item
}

func releaseActiveCounter(counts map[string]int, key string) {
	if counts[key] <= 1 {
		delete(counts, key)
		return
	}
	counts[key]--
}

func (d *Dispatcher) nextPollWait(ctx context.Context, claimErr error, claimedCount, active int) time.Duration {
	if claimErr != nil || d.customPollInterval {
		return d.pollInterval
	}
	nextReader, ok := d.repo.(interface {
		NextDueWebhookDeliveryAt(context.Context) (time.Time, bool, error)
	})
	if !ok {
		return d.pollInterval
	}
	idleWait := d.idlePollInterval
	if idleWait <= 0 {
		idleWait = defaultIdlePollInterval
	}
	nextAt, hasNext, err := nextReader.NextDueWebhookDeliveryAt(ctx)
	if err != nil {
		return d.pollInterval
	}
	if !hasNext {
		if active > 0 {
			return d.pollInterval
		}
		return idleWait
	}
	now := time.Now()
	if claimedCount == 0 && !nextAt.After(now) {
		// Due row was skipped (e.g. locked by another worker); fall back to pollInterval
		// instead of spinning at minDynamicWakeDelay.
		return d.pollInterval
	}
	wait := nextAt.Sub(now)
	if wait < minDynamicWakeDelay {
		return minDynamicWakeDelay
	}
	if wait > idleWait {
		return idleWait
	}
	return wait
}

func (d *Dispatcher) run(ctx context.Context) {
	defer d.wg.Done()
	var repoWake <-chan struct{}
	if notifier, ok := d.repo.(interface {
		WebhookDeliveryWake() <-chan struct{}
	}); ok {
		repoWake = notifier.WebhookDeliveryWake()
	}
	timer := time.NewTimer(d.pollInterval)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()
	resetTimer := func(wait time.Duration) {
		if wait <= 0 {
			wait = minDynamicWakeDelay
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)
	}
	finished := make(chan store.PoolWebhookDelivery, defaultConcurrency)
	hosts, clients := make(map[string]int), make(map[string]int)
	var queue []store.PoolWebhookPayloadSource
	active := 0
	var workers sync.WaitGroup
	defer workers.Wait()
	defer func() {
		// Release claimed but unsent events for retry during shutdown.
		for _, src := range queue {
			d.releaseWithTimeout(src.Delivery)
		}
	}()
	for {
		if ctx.Err() != nil {
			return
		}
		// Keep the local queue bounded by one batch, including running sends.
		var claimErr error
		claimedCount := 0
		if room := defaultBatchSize - active - len(queue); room > 0 {
			batch, err := d.repo.ClaimDueWebhookDeliveries(ctx, room)
			if err == nil {
				claimedCount = len(batch)
				queue = append(queue, batch...)
			} else {
				claimErr = err
			}
		}
		for active < defaultConcurrency && len(queue) > 0 && ctx.Err() == nil {
			src := popFair(&queue, hosts, clients)
			hosts[webhookHost(src.Delivery.WebhookURL)]++
			clients[src.Delivery.ClientID]++
			active++
			workers.Add(1)
			go func() {
				defer workers.Done()
				d.deliverOne(ctx, src)
				finished <- src.Delivery
			}()
		}
		if ctx.Err() != nil {
			return
		}
		if len(queue) > 0 {
			// Local buffer is full and all worker slots are occupied; wait for a slot.
			select {
			case <-ctx.Done():
				return
			case del := <-finished:
				active--
				releaseActiveCounter(hosts, webhookHost(del.WebhookURL))
				releaseActiveCounter(clients, del.ClientID)
			}
			continue
		}
		resetTimer(d.nextPollWait(ctx, claimErr, claimedCount, active))
		select {
		case <-ctx.Done():
			return
		case del := <-finished:
			active--
			releaseActiveCounter(hosts, webhookHost(del.WebhookURL))
			releaseActiveCounter(clients, del.ClientID)
		case <-d.wakeCh:
		case <-repoWake:
		case <-timer.C:
		}
	}
}

// Wake triggers an immediate non-blocking outbox drain.
func (d *Dispatcher) Wake() {
	if d == nil {
		return
	}
	select {
	case d.wakeCh <- struct{}{}:
	default:
	}
}

func (d *Dispatcher) Stop() {
	if d == nil {
		return
	}
	d.stopOnce.Do(func() {
		d.lifecycleMu.Lock()
		d.stopped = true
		d.stopCancel()
		if d.cancel != nil {
			d.cancel()
		}
		d.lifecycleMu.Unlock()
		d.wg.Wait()
		if tr, ok := d.client.Transport.(interface{ CloseIdleConnections() }); ok {
			tr.CloseIdleConnections()
		}
	})
}

func (d *Dispatcher) ProcessOnce(ctx context.Context) {
	if d == nil || d.repo == nil || ctx.Err() != nil {
		return
	}
	d.lifecycleMu.Lock()
	if d.stopped {
		d.lifecycleMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	stopCallback := context.AfterFunc(d.stopContext, cancel)
	d.wg.Add(1)
	d.lifecycleMu.Unlock()
	defer func() {
		stopCallback()
		cancel()
		d.wg.Done()
	}()
	batch, err := d.repo.ClaimDueWebhookDeliveries(ctx, defaultBatchSize)
	if err != nil || len(batch) == 0 {
		return
	}
	finished := make(chan store.PoolWebhookDelivery, defaultConcurrency)
	hosts, clients := make(map[string]int), make(map[string]int)
	active := 0
	var wg sync.WaitGroup
	defer wg.Wait()
	for len(batch) > 0 || active > 0 {
		if ctx.Err() != nil {
			for _, src := range batch {
				d.releaseWithTimeout(src.Delivery)
			}
			return
		}
		for len(batch) > 0 && active < defaultConcurrency {
			src := popFair(&batch, hosts, clients)
			hosts[webhookHost(src.Delivery.WebhookURL)]++
			clients[src.Delivery.ClientID]++
			active++
			wg.Add(1)
			go func() {
				defer wg.Done()
				d.deliverOne(ctx, src)
				finished <- src.Delivery
			}()
		}
		select {
		case del := <-finished:
			active--
			releaseActiveCounter(hosts, webhookHost(del.WebhookURL))
			releaseActiveCounter(clients, del.ClientID)
		case <-ctx.Done():
		}
	}
}

func (d *Dispatcher) completeWithTimeout(del store.PoolWebhookDelivery, delivered bool, httpStatus int, lastErr string) {
	d.recordJourney(del, delivered, httpStatus)
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.repo.CompleteWebhookDelivery(saveCtx, del.ID, del.ClaimToken, delivered, httpStatus, lastErr, retryBackoff(del.Attempts), defaultMaxAttempts); err != nil && d.logger != nil {
		d.logger.Warn("保存 Webhook 投递状态未完成", "event_id", del.EventID, "client_id", del.ClientID, "error", err)
	}
}

func (d *Dispatcher) releaseWithTimeout(del store.PoolWebhookDelivery) {
	releaser, ok := d.repo.(interface {
		ReleaseWebhookDeliveryClaim(context.Context, int64, string) error
	})
	if !ok {
		d.completeWithTimeout(del, false, 0, "dispatcher_stopped")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := releaser.ReleaseWebhookDeliveryClaim(ctx, del.ID, del.ClaimToken); err != nil && d.logger != nil {
		d.logger.Warn("释放未发送 Webhook 领取未完成", "event_id", del.EventID, "client_id", del.ClientID, "error", err)
	}
}

func (d *Dispatcher) cancelWithTimeout(del store.PoolWebhookDelivery, reason string) {
	saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := d.repo.CancelWebhookDelivery(saveCtx, del.ID, del.ClaimToken, reason); err != nil && d.logger != nil {
		d.logger.Warn("取消已失效 Webhook 投递未完成", "event_id", del.EventID, "client_id", del.ClientID, "error", err)
	}
}

func (d *Dispatcher) deliverOne(ctx context.Context, src store.PoolWebhookPayloadSource) {
	select {
	case d.sendSlots <- struct{}{}:
		defer func() { <-d.sendSlots }()
	case <-ctx.Done():
		d.releaseWithTimeout(src.Delivery)
		return
	}
	del := src.Delivery
	if ctx.Err() != nil {
		d.releaseWithTimeout(del)
		return
	}
	authCtx, authCancel := context.WithTimeout(ctx, 3*time.Second)
	authorized, revokeReason, authErr := d.repo.VerifyWebhookStillAuthorized(authCtx, del)
	authCancel()
	if authErr != nil {
		if ctx.Err() != nil {
			d.releaseWithTimeout(del)
		} else {
			d.completeWithTimeout(del, false, 0, "verify_authorization_failed")
		}
		return
	}
	if !authorized {
		d.cancelWithTimeout(del, revokeReason)
		return
	}
	if del.EventType == "otp.extracted" && strings.TrimSpace(src.OTP) == "" {
		d.cancelWithTimeout(del, "empty_otp_payload")
		return
	}
	if _, err := ValidateTargetURL(del.WebhookURL, d.allowInsecureTest); err != nil {
		d.completeWithTimeout(del, false, 0, err.Error())
		return
	}

	payload := map[string]any{
		"event_id":   del.EventID,
		"event_type": store.NormalizedWebhookEvent(del.EventType),
		"project":    del.Project,
		"timestamp":  src.EventTime.UTC().Format(time.RFC3339),
	}
	if del.EventType == "webhook.test" {
		payload["test"] = true
		payload["message"] = "iCloud-Mail webhook verification ping"
	} else {
		payload["email"] = src.Email
		payload["alias_id"] = del.AliasID
		if src.OTP != "" {
			payload["otp"] = src.OTP
		}
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		d.completeWithTimeout(del, false, 0, "marshal_payload_failed")
		return
	}
	if journal, ok := d.repo.(deliveryJournal); ok {
		rawBody, err = journal.PrepareWebhookDelivery(ctx, del, rawBody)
		if err != nil {
			d.releaseWithTimeout(del)
			return
		}
		started := time.Now()
		defer func() {
			saveCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := journal.RecordWebhookDuration(saveCtx, del, time.Since(started)); err != nil && d.logger != nil {
				d.logger.Warn("Webhook duration persistence failed", "event_id", del.EventID)
			}
		}()
	}
	defer clear(rawBody)
	var envelope struct {
		EventType string `json:"event_type"`
	}
	if err := json.Unmarshal(rawBody, &envelope); err != nil {
		d.completeWithTimeout(del, false, 0, "invalid_payload")
		return
	}

	tsHeader := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, del.WebhookURL, bytes.NewReader(rawBody))
	if err != nil {
		d.completeWithTimeout(del, false, 0, "invalid_request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "iCloudMail-Webhook/2.0")
	req.Header.Set("X-ICloudMail-Event-ID", del.EventID)
	req.Header.Set("X-ICloudMail-Delivery-ID", del.EventID)
	req.Header.Set("X-ICloudMail-Event", envelope.EventType)
	req.Header.Set("X-ICloudMail-Timestamp", tsHeader)

	if strings.TrimSpace(del.WebhookSecretCiphertext) != "" {
		if d.decryptClientSecret == nil && d.decryptSecret == nil {
			d.completeWithTimeout(del, false, 0, "webhook_secret_decrypt_unavailable")
			return
		}
		var (
			secret string
			decErr error
		)
		if d.decryptClientSecret != nil {
			secret, decErr = d.decryptClientSecret(del.ClientID, del.WebhookSecretCiphertext)
		} else {
			secret, decErr = d.decryptSecret(del.WebhookSecretCiphertext)
		}
		if decErr != nil || secret == "" {
			d.completeWithTimeout(del, false, 0, "webhook_secret_decrypt_failed")
			return
		}
		req.Header.Set("X-ICloudMail-Signature", SignPayload(secret, tsHeader, rawBody))
	}

	resp, err := d.client.Do(req)
	if err != nil {
		msg := "upstream_delivery_failed"
		if errors.Is(err, ErrBlockedWebhookAddress) {
			msg = ErrBlockedWebhookAddress.Error()
		} else if errors.Is(err, context.DeadlineExceeded) {
			msg = "delivery_timeout"
		}
		d.completeWithTimeout(del, false, 0, msg)
		if d.logger != nil {
			d.logger.Warn("项目 Webhook 投递未成功", "event_id", del.EventID, "client_id", del.ClientID, "event_type", del.EventType, "attempts", del.Attempts, "reason", msg)
		}
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
	_ = resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		d.completeWithTimeout(del, true, resp.StatusCode, "")
		return
	}
	reason := fmt.Sprintf("http_status_%d", resp.StatusCode)
	d.completeWithTimeout(del, false, resp.StatusCode, reason)
}

func retryBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 5 * time.Second
	case attempt == 2:
		return 20 * time.Second
	case attempt == 3:
		return 60 * time.Second
	default:
		return 3 * time.Minute
	}
}
