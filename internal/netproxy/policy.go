package netproxy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

const (
	// EnvBlockPrivate switches the dial guard to strict mode: RFC 1918, ULA and
	// carrier-grade NAT proxy addresses are refused as well.
	EnvBlockPrivate = "ICLOUD_API_PROXY_BLOCK_PRIVATE"
	// EnvAllowCIDRs lists CIDRs or literal IPs that bypass every proxy address
	// restriction (for example 127.0.0.1/32 for a host-local proxy in a native
	// deployment). Entries are separated by commas, semicolons or whitespace.
	EnvAllowCIDRs = "ICLOUD_API_PROXY_ALLOW_CIDRS"
)

// ErrBlockedAddress reports that a proxy hop resolved to an address which the
// proxy network policy refuses to dial.
var ErrBlockedAddress = errors.New("proxy address is blocked by network policy")

// Policy decides which addresses an account proxy may point at. Loopback,
// link-local (including cloud metadata), unspecified and multicast addresses
// are always refused unless explicitly allow-listed. Private ranges are
// refused only in strict mode so that LAN and Docker-host proxies keep working.
type Policy struct {
	BlockPrivate bool
	Allow        []netip.Prefix
}

var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("fd00:ec2::/32"),
	netip.MustParsePrefix("0.0.0.0/8"),
}

var privateExtraPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("fec0::/10"),
}

// ParsePolicy parses the textual form of both environment variables.
func ParsePolicy(blockPrivate, allowCIDRs string) (Policy, error) {
	var policy Policy
	if value := strings.TrimSpace(blockPrivate); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return Policy{}, fmt.Errorf("%s 必须是布尔值", EnvBlockPrivate)
		}
		policy.BlockPrivate = parsed
	}
	for _, entry := range strings.FieldsFunc(allowCIDRs, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			addr, addrErr := netip.ParseAddr(entry)
			if addrErr != nil {
				return Policy{}, fmt.Errorf("%s 包含无效的 CIDR 或 IP: %q", EnvAllowCIDRs, entry)
			}
			prefix = netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen())
		} else if addr := prefix.Addr(); addr.Is4In6() && prefix.Bits() >= 96 {
			prefix = netip.PrefixFrom(addr.Unmap(), prefix.Bits()-96)
		}
		policy.Allow = append(policy.Allow, prefix.Masked())
	}
	return policy, nil
}

// PolicyFromEnv reads the proxy policy from the process environment.
func PolicyFromEnv() (Policy, error) {
	return ParsePolicy(os.Getenv(EnvBlockPrivate), os.Getenv(EnvAllowCIDRs))
}

var (
	defaultPolicyOnce sync.Once
	defaultPolicy     atomic.Pointer[Policy]
)

// DefaultPolicy returns the process-wide policy, initialised lazily from the
// environment. Invalid values fall back to the safe built-in defaults; startup
// configuration validation reports them to the operator before that happens.
func DefaultPolicy() Policy {
	defaultPolicyOnce.Do(func() {
		if defaultPolicy.Load() != nil {
			return
		}
		policy, err := PolicyFromEnv()
		if err != nil {
			policy = Policy{}
		}
		defaultPolicy.Store(&policy)
	})
	return *defaultPolicy.Load()
}

// SetDefaultPolicy replaces the process-wide policy. It is intended for
// startup wiring and tests.
func SetDefaultPolicy(policy Policy) {
	defaultPolicyOnce.Do(func() {})
	defaultPolicy.Store(&policy)
}

func (p Policy) allowed(ip netip.Addr) bool {
	for _, prefix := range p.Allow {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// Check returns ErrBlockedAddress when ip may not be dialed as a proxy hop.
func (p Policy) Check(ip netip.Addr) error {
	ip = normalizeIP(ip)
	if !ip.IsValid() {
		return ErrBlockedAddress
	}
	if p.allowed(ip) {
		return nil
	}
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return ErrBlockedAddress
	}
	for _, prefix := range metadataPrefixes {
		if prefix.Contains(ip) {
			return ErrBlockedAddress
		}
	}
	if p.BlockPrivate && isPrivateIP(ip) {
		return ErrBlockedAddress
	}
	return nil
}

// CheckHost applies the policy to a literal IP host. Names cannot be judged
// before resolution and are checked per connection by the dial guard.
func (p Policy) CheckHost(host string) error {
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return nil
	}
	return p.Check(ip)
}

// CheckEndpoint validates the literal host of a proxy endpoint string.
func (p Policy) CheckEndpoint(raw string) error {
	endpoint, err := Parse(raw)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(endpoint.address)
	if err != nil {
		return err
	}
	return p.CheckHost(host)
}

func normalizeIP(ip netip.Addr) netip.Addr {
	if !ip.IsValid() {
		return ip
	}
	return ip.WithZone("").Unmap()
}

func isPrivateIP(ip netip.Addr) bool {
	if ip.IsPrivate() {
		return true
	}
	for _, prefix := range privateExtraPrefixes {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

// isInternalIP reports addresses that are not routable on the public Internet.
// Failures towards them are reported without stage detail so proxy tests
// cannot be used to map internal networks.
func isInternalIP(ip netip.Addr) bool {
	ip = normalizeIP(ip)
	if !ip.IsValid() {
		return true
	}
	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || isPrivateIP(ip)
}

// guardControl is a net.Dialer.Control hook. It runs after name resolution
// for every connection attempt, so DNS rebinding cannot reach a blocked address.
func guardControl(policy Policy, internal *atomic.Bool) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return ErrBlockedAddress
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return ErrBlockedAddress
		}
		if internal != nil && isInternalIP(ip) {
			internal.Store(true)
		}
		return policy.Check(ip)
	}
}
