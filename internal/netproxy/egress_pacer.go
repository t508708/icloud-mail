package netproxy

import (
	"context"
	"sync"
	"time"
)

type manualEgressKey struct{}
type backgroundManagementKey struct{}

// WithManualEgress exempts an interactive request from local background pacing.
func WithManualEgress(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, manualEgressKey{}, true)
}

// WithoutManualEgress explicitly strips any inherited manual-egress exemption
// so detached background or batch workers never bypass local protections.
func WithoutManualEgress(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, manualEgressKey{}, false)
}

func ManualEgress(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	manual, _ := ctx.Value(manualEgressKey{}).(bool)
	return manual
}

// WithBackgroundManagement marks a mail round without pacing ordinary IMAP.
// Only a management request's guard consumes this marker.
func WithBackgroundManagement(ctx context.Context, deferred error) context.Context {
	return context.WithValue(ctx, backgroundManagementKey{}, deferred)
}

func BackgroundManagementDeferred(ctx context.Context) error {
	if ManualEgress(ctx) {
		return nil
	}
	deferred, _ := ctx.Value(backgroundManagementKey{}).(error)
	return deferred
}

// EgressRouteKey groups requests by proxy hops without including credentials.
func EgressRouteKey(cfg Config) (string, error) {
	if cfg.Endpoint == "" {
		return "direct", nil
	}
	end, err := Parse(cfg.Endpoint)
	if err != nil {
		return "", err
	}
	key := end.String()
	if cfg.Upstream != "" {
		upstream, err := Parse(cfg.Upstream)
		if err != nil {
			return "", err
		}
		key += "|" + upstream.String()
	}
	return key, nil
}

var BackgroundEgress EgressPacer

type egressPacerRoute struct {
	next     time.Time
	renewals int
}

// EgressPacer shares start spacing across background operations and limits
// concurrent renewals per route. The zero value is ready for use.
type EgressPacer struct {
	mu     sync.Mutex
	routes map[string]egressPacerRoute
	swept  time.Time
}

// TryStart never waits for a route. A positive retry delay means no admission.
// Call release after every admitted renewal.
func (p *EgressPacer) TryStart(ctx context.Context, key string, now time.Time, spacing time.Duration, renewal bool) (release func(), retry time.Duration) {
	if ManualEgress(ctx) {
		return func() {}, 0
	}
	if key == "" {
		key = "direct"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.routes == nil {
		p.routes = make(map[string]egressPacerRoute)
	}
	if now.Sub(p.swept) >= time.Minute {
		p.swept = now
		for key, route := range p.routes {
			if route.renewals == 0 && !now.Before(route.next) {
				delete(p.routes, key)
			}
		}
	}
	route := p.routes[key]
	if delay := route.next.Sub(now); delay > 0 {
		return nil, delay
	}
	if renewal && route.renewals >= 2 {
		return nil, 250 * time.Millisecond
	}
	route.next = now.Add(spacing)
	if renewal {
		route.renewals++
	}
	p.routes[key] = route
	if !renewal {
		return func() {}, 0
	}
	return sync.OnceFunc(func() {
		p.mu.Lock()
		route := p.routes[key]
		route.renewals--
		p.routes[key] = route
		p.mu.Unlock()
	}), 0
}
