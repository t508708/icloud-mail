package applenative

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

var ErrSidecarNodeUnknown = errors.New("DEVICE_SIDECAR_NODE_UNKNOWN")
var ErrSidecarAffinityCapacity = errors.New("DEVICE_SIDECAR_AFFINITY_CAPACITY")

const (
	sidecarAffinityLimit = 4096
	sidecarInstanceTTL   = 5 * time.Minute
)

type sidecarInstanceEntry struct {
	id      string
	expires time.Time
}

// DeviceSidecarPool pins each account until SetAffinity explicitly moves it.
type DeviceSidecarPool struct {
	mu          sync.Mutex
	nodes       map[string]*DeviceSidecarClient
	affinity    map[int64]string
	instanceIDs map[string]sidecarInstanceEntry
}

type SidecarNodeDiagnostics struct {
	Node        string             `json:"node"`
	Healthy     bool               `json:"healthy"`
	Status      string             `json:"status"`
	Diagnostics SidecarDiagnostics `json:"diagnostics"`
}

func NewDeviceSidecarPool(nodes map[string]string, token string, timeout time.Duration) (*DeviceSidecarPool, error) {
	if len(nodes) > 64 || len(token) > 4096 || strings.ContainsAny(token, " \t\r\n") {
		return nil, ErrSidecarFailed
	}
	p := &DeviceSidecarPool{
		nodes:       make(map[string]*DeviceSidecarClient, len(nodes)),
		affinity:    make(map[int64]string),
		instanceIDs: make(map[string]sidecarInstanceEntry, len(nodes)),
	}
	for name, address := range nodes {
		if !sidecarNodeName(name) || !sidecarPrivateURL(address) {
			return nil, ErrSidecarFailed
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DialContext = sidecarPrivateDial
		transport.MaxConnsPerHost = 8
		hardenHTTPTransport(transport, false)
		p.nodes[name] = NewDeviceSidecarClient(address, token, transport, timeout)
	}
	return p, nil
}

func sidecarNodeName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func sidecarPrivateIP(ip net.IP) bool { return ip.IsPrivate() || ip.IsLoopback() }

func sidecarPrivateURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return false
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if ip := net.ParseIP(host); ip != nil {
		return sidecarPrivateIP(ip)
	}
	return strings.EqualFold(host, "localhost") || sidecarNodeName(host)
}

// Resolve and dial private addresses directly, including after DNS changes.
func sidecarPrivateDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrSidecarFailed
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, ErrSidecarFailed
	}
	for _, ip := range ips {
		if !sidecarPrivateIP(ip.IP) {
			return nil, ErrSidecarFailed
		}
	}
	dialer := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
	}
	return nil, ErrSidecarFailed
}

func (p *DeviceSidecarPool) Node(name string) (*DeviceSidecarClient, error) {
	if p == nil || len(p.nodes) == 0 {
		return nil, ErrSidecarNotConfigured
	}
	client, ok := p.nodes[name]
	if !ok {
		return nil, ErrSidecarNodeUnknown
	}
	return client, nil
}

// HasSingleDefaultNode reports whether the pool is a single-node deployment
// containing only the "default" node.
func (p *DeviceSidecarPool) HasSingleDefaultNode() bool {
	if p == nil || len(p.nodes) != 1 {
		return false
	}
	_, exists := p.nodes["default"]
	return exists
}

func canonicalSidecarOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}

func validSidecarInstanceID(raw string) (string, bool) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 128 || strings.ContainsAny(id, " \t\r\n\x00") {
		return "", false
	}
	return id, true
}

func (p *DeviceSidecarPool) nodeInstanceID(ctx context.Context, name string, client *DeviceSidecarClient) (string, bool) {
	now := time.Now()
	p.mu.Lock()
	cached, exists := p.instanceIDs[name]
	p.mu.Unlock()
	if exists && cached.id != "" && now.Before(cached.expires) {
		return cached.id, true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, client.baseURL+"/healthz", nil)
	if err != nil {
		return "", false
	}
	resp, err := client.client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
	if err != nil || len(data) > 64<<10 {
		return "", false
	}
	var out struct {
		Status         string `json:"status"`
		NodeInstanceID string `json:"node_instance_id"`
	}
	if json.Unmarshal(data, &out) != nil || out.Status != "ok" {
		return "", false
	}
	id, ok := validSidecarInstanceID(out.NodeInstanceID)
	if !ok {
		return "", false
	}
	p.mu.Lock()
	p.instanceIDs[name] = sidecarInstanceEntry{id: id, expires: time.Now().Add(sidecarInstanceTTL)}
	p.mu.Unlock()
	return id, true
}

// SameNode recognizes two names configured with the same normalized origin or
// reporting the same non-empty Sidecar /healthz node_instance_id.
func (p *DeviceSidecarPool) SameNode(first, second string) (bool, error) {
	return p.SameNodeContext(context.Background(), first, second)
}

func (p *DeviceSidecarPool) SameNodeContext(ctx context.Context, first, second string) (bool, error) {
	a, err := p.Node(first)
	if err != nil {
		return false, err
	}
	b, err := p.Node(second)
	if err != nil {
		return false, err
	}
	if first == second {
		return true, nil
	}
	originA, okA := canonicalSidecarOrigin(a.baseURL)
	originB, okB := canonicalSidecarOrigin(b.baseURL)
	if okA && okB && originA == originB {
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	idA, ok := p.nodeInstanceID(probeCtx, first, a)
	if !ok {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return false, nil
	}
	idB, ok := p.nodeInstanceID(probeCtx, second, b)
	if !ok {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return false, nil
	}
	return idA == idB, nil
}

func (p *DeviceSidecarPool) NodeFor(accountID int64, egressGroup string) (string, error) {
	if p == nil || len(p.nodes) == 0 {
		return "", ErrSidecarNotConfigured
	}
	if accountID <= 0 {
		return "", ErrSidecarFailed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if node, exists := p.affinity[accountID]; exists {
		return node, nil
	}
	if len(p.affinity) >= sidecarAffinityLimit {
		return "", ErrSidecarAffinityCapacity
	}
	name, err := p.SelectNode(egressGroup)
	if err != nil {
		return "", err
	}
	p.affinity[accountID] = name
	return name, nil
}

// SelectNode chooses a candidate for callers that persist their own routing.
func (p *DeviceSidecarPool) SelectNode(egressGroup string) (string, error) {
	if p == nil || len(p.nodes) == 0 {
		return "", ErrSidecarNotConfigured
	}
	name := strings.TrimSpace(egressGroup)
	if name == "" {
		name = "default"
	}
	if _, exists := p.nodes[name]; !exists {
		return "", ErrSidecarNodeUnknown
	}
	return name, nil
}

func (p *DeviceSidecarPool) ClientFor(accountID int64, egressGroup string) (*DeviceSidecarClient, error) {
	name, err := p.NodeFor(accountID, egressGroup)
	if err != nil {
		return nil, err
	}
	return p.Node(name)
}

// SetAffinity changes routing only; the caller owns snapshot migration.
func (p *DeviceSidecarPool) SetAffinity(accountID int64, node string) error {
	if _, err := p.Node(node); err != nil {
		return err
	}
	if accountID <= 0 {
		return ErrSidecarFailed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.affinity[accountID]; !exists && len(p.affinity) >= sidecarAffinityLimit {
		return ErrSidecarAffinityCapacity
	}
	p.affinity[accountID] = node
	return nil
}

// ForgetAffinity releases a pin after its account has been retired.
func (p *DeviceSidecarPool) ForgetAffinity(accountID int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	delete(p.affinity, accountID)
	p.mu.Unlock()
}

// Diagnostics has a shared five-second deadline and at most four requests in flight.
func (p *DeviceSidecarPool) Diagnostics(ctx context.Context) []SidecarNodeDiagnostics {
	if p == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	names := make([]string, 0, len(p.nodes))
	for name := range p.nodes {
		names = append(names, name)
	}
	sort.Strings(names)
	results := make([]SidecarNodeDiagnostics, len(names))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for worker := 0; worker < min(4, len(names)); worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				item := SidecarNodeDiagnostics{Node: names[i], Status: "unavailable"}
				if diag, err := p.nodes[names[i]].Diagnostics(ctx); err == nil {
					// Do not forward strings supplied by the remote process.
					diag.LibrarySHA256 = ""
					diag.Status = "ok"
					item.Healthy, item.Status, item.Diagnostics = true, "ok", diag
				}
				results[i] = item
			}
		}()
	}
	for i := range names {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

func (p *DeviceSidecarPool) Health(ctx context.Context) []SidecarNodeDiagnostics {
	return p.Diagnostics(ctx)
}
