package mail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

const (
	defaultIMAPTimeout   = 8 * time.Second
	defaultMaxAliases    = domain.MaxEnabledAliasesPerAccount
	defaultMaxCandidates = 1024
	// Message bodies use a combined FETCH and each batch commits atomically.
	// Small default batches can save progress before exhausting the sync budget.
	defaultMaxIncrementalCandidates = 32
	maxIncrementalCandidates        = 256
	defaultMaxHeaderBytes           = 128 << 10
	defaultMaxMessageBytes          = 100 << 20
	defaultMaxBodyBytes             = 512 << 10
	// Sequence discovery includes one leading/trailing sentinel around a batch.
	maxSequenceFetchMessages = defaultMaxCandidates + 1
)

var (
	ErrAccountDisabled      = errors.New("mail account is disabled")
	ErrAliasAccountMismatch = errors.New("alias does not belong to account")
	ErrInvalidAlias         = errors.New("invalid alias")
	ErrInvalidIMAPConfig    = errors.New("invalid IMAP configuration")
	ErrTooManyAliases       = errors.New("too many aliases")
)

// Fetcher incrementally archives every message after the committed account
// cursor. It never changes upstream flags and never backfills the mailbox when
// a cursor is first created or UIDVALIDITY changes.
type Fetcher struct {
	IMAPTimeout time.Duration
	// ProxyAccountDecrypt binds saved account proxy decryption to the owning account ID and field ("endpoint" or "upstream").
	ProxyAccountDecrypt func(accountID int64, field, ciphertext string) (string, error)
	// ProxyDecrypt is assigned at startup to decrypt saved account proxy endpoints.
	ProxyDecrypt func(string) (string, error)
	MaxAliases   int
	// MaxCandidates bounds the recent UID window established on a reset.
	MaxCandidates             int
	MaxIncrementalCandidates  int
	MaxHeaderBytes            int
	MaxMessageBytes           int
	MaxBodyBytes              int
	MaxParsedMessageBytes     int
	ActiveRecentWindow        time.Duration
	AllowWeakRecipientHeaders bool
	// CNIMAPDirect allows mainland China IMAP hosts (*.icloud.com.cn and
	// imap.mail.me.com.cn) to bypass the global default egress proxy when an
	// account has no dedicated proxy configured. Defaults to false.
	CNIMAPDirect bool
	// ArchiveTempDir receives complete MIME literals before the store publishes
	// them atomically into the archive tree.
	ArchiveTempDir     string
	nativeAuthProvider NativeAuthProvider
	nativeObservers    nativeIMAPObservers
	connections        connectionPool
	junkCache          junkMailboxCache
	guardMu            sync.RWMutex
	egressGuard        func(ctx context.Context, accountID int64) error
	egressPacer        *EgressPacer

	now func() time.Time
}

// SetEgressGuard registers an anti-ban / emergency-stop gate invoked before
// acquiring or dialing upstream IMAP connections.
func (f *Fetcher) SetEgressGuard(fn func(ctx context.Context, accountID int64) error) {
	if f == nil {
		return
	}
	f.guardMu.Lock()
	f.egressGuard = fn
	f.guardMu.Unlock()
}

func (f *Fetcher) currentEgressGuard() func(ctx context.Context, accountID int64) error {
	if f == nil {
		return nil
	}
	f.guardMu.RLock()
	fn := f.egressGuard
	f.guardMu.RUnlock()
	return fn
}

func (f *Fetcher) currentEgressPacer() *EgressPacer {
	if f == nil {
		return nil
	}
	f.guardMu.RLock()
	p := f.egressPacer
	f.guardMu.RUnlock()
	if p != nil {
		return p
	}
	f.guardMu.Lock()
	if f.egressPacer == nil {
		f.egressPacer = NewEgressPacer(DefaultEgressPacerConfig())
	}
	p = f.egressPacer
	f.guardMu.Unlock()
	return p
}

// EgressPacer returns the shared cold-dial egress pacer for this Fetcher.
func (f *Fetcher) EgressPacer() *EgressPacer {
	return f.currentEgressPacer()
}

// SetEgressBreakerStateFunc registers a circuit-breaker state callback on the
// Fetcher's shared egress pacer.
func (f *Fetcher) SetEgressBreakerStateFunc(fn EgressBreakerStateFunc) {
	if f == nil {
		return
	}
	f.currentEgressPacer().SetBreakerStateFunc(fn)
}

// SetEgressPacerConfig updates the Fetcher's egress pacer configuration while
// preserving any registered circuit-breaker state callback.
func (f *Fetcher) SetEgressPacerConfig(cfg EgressPacerConfig) {
	if f == nil {
		return
	}
	f.currentEgressPacer().UpdateConfig(cfg)
}

// NewFetcher returns a fetcher with production defaults. Configuration may
// override the exported limits before the first synchronization.
func NewFetcher() *Fetcher {
	return &Fetcher{
		IMAPTimeout:              defaultIMAPTimeout,
		MaxAliases:               defaultMaxAliases,
		MaxCandidates:            defaultMaxCandidates,
		MaxIncrementalCandidates: defaultMaxIncrementalCandidates,
		MaxHeaderBytes:           defaultMaxHeaderBytes,
		MaxMessageBytes:          defaultMaxMessageBytes,
		MaxBodyBytes:             defaultMaxBodyBytes,
		egressPacer:              NewEgressPacer(DefaultEgressPacerConfig()),
		now:                      time.Now,
	}
}

// FetchIncremental reads one bounded account-level UID window and routes each
// message locally to every matching alias.
func (f *Fetcher) FetchIncremental(
	ctx context.Context,
	account domain.Account,
	password string,
	aliases []domain.Alias,
	previous *domain.IMAPSyncState,
	snapshotPositions map[int64]domain.MailboxSnapshotPosition,
) (domain.MailboxSyncResult, error) {
	return f.fetchArchiveIncremental(
		ctx, account, password, aliases, previous, snapshotPositions, f.settings(),
	)
}

func (f *Fetcher) FetchActiveIncremental(ctx context.Context, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState, positions map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	settings := f.settings()
	settings.activeRecent = true
	return f.fetchArchiveIncremental(ctx, account, password, aliases, previous, positions, settings)
}

// FetchAliasIncremental searches upstream recipient headers before downloading
// content. Its cursor belongs to this alias, never to the whole account.
func (f *Fetcher) FetchAliasIncremental(ctx context.Context, account domain.Account, password string, alias domain.Alias, knownAliases []domain.Alias, previous *domain.IMAPSyncState, positions map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	if !alias.Enabled || alias.ID < 1 || alias.AccountID != account.ID {
		return domain.MailboxSyncResult{}, ErrInvalidAlias
	}
	if knownAliases == nil {
		knownAliases = []domain.Alias{alias}
	}
	targetKnown := false
	for _, known := range knownAliases {
		if known.ID == alias.ID {
			if !known.Enabled || known.AccountID != alias.AccountID || known.Address != alias.Address {
				return domain.MailboxSyncResult{}, ErrInvalidAlias
			}
			targetKnown = true
		}
	}
	if !targetKnown {
		return domain.MailboxSyncResult{}, ErrInvalidAlias
	}
	if err := validateLegacySnapshotPositions([]domain.Alias{alias}, positions); err != nil {
		return domain.MailboxSyncResult{}, err
	}
	settings := f.settings()
	settings.targetAliasAddress = alias.Address
	settings.targetAliasID = alias.ID
	return f.fetchArchiveIncremental(ctx, account, password, knownAliases, previous, positions, settings)
}

type fetchSettings struct {
	pool                      *connectionPool
	junkCache                 *junkMailboxCache
	egressGuard               func(ctx context.Context, accountID int64) error
	egressPacer               *EgressPacer
	connection                *activeConnection
	tlsSessionCache           *netproxy.AppleUTLSSessionCache
	nativeObservers           *nativeIMAPObservers
	nativeAuth                *NativeIMAPAuth
	nativeRefresh             func(context.Context) (NativeIMAPAuth, error)
	nativeDeny                func(context.Context) error
	nativeSensitive           *nativeSensitiveSet
	proxy                     *netproxy.Config
	proxyFromDefault          bool
	cnIMAPDirect              bool
	forIdleWatch              bool
	onSlotAcquired            func()
	targetAliasAddress        string
	targetAliasID             int64
	timeout                   time.Duration
	maxAliases                int
	maxCandidates             int
	maxIncrementalCandidates  int
	maxHeaderBytes            int
	maxMessageBytes           int
	maxBodyBytes              int
	maxParsedMessageBytes     int
	allowWeakRecipientHeaders bool
	now                       func() time.Time
	archiveTempDir            string
	activeRecent              bool
	activeRecentWindow        time.Duration
}

func (f *Fetcher) cnIMAPDirectEnabled() bool {
	return (f != nil && f.CNIMAPDirect) || netproxy.CNIMAPDirect()
}

func (settings fetchSettings) effectiveProxy(hostOrAddr string) *netproxy.Config {
	if settings.proxy == nil {
		return nil
	}
	if settings.proxyFromDefault && settings.cnIMAPDirect && netproxy.IsCNIMAPHost(hostOrAddr) {
		return nil
	}
	return settings.proxy
}

func (f *Fetcher) accountSettings(account domain.Account, settings fetchSettings) (fetchSettings, error) {
	if !settings.cnIMAPDirect && f.cnIMAPDirectEnabled() {
		settings.cnIMAPDirect = true
	}
	if account.Proxy == nil || !account.Proxy.Enabled {
		if settings.cnIMAPDirect &&
			domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative &&
			netproxy.IsCNIMAPHost(account.IMAPHost) {
			settings.proxy = nil
			settings.proxyFromDefault = false
			return settings, nil
		}
		fallback := netproxy.DefaultEgress()
		if strings.TrimSpace(fallback.Endpoint) == "" {
			settings.proxy = nil
			settings.proxyFromDefault = false
			return settings, nil
		}
		if err := fallback.Validate(); err != nil {
			return settings, fmt.Errorf("invalid default proxy settings: %w", err)
		}
		settings.proxy = &fallback
		settings.proxyFromDefault = true
		return settings, nil
	}
	if f == nil || (f.ProxyAccountDecrypt == nil && f.ProxyDecrypt == nil) {
		return settings, errors.New("IMAP account proxy decryptor is unavailable")
	}
	if account.Proxy.AccountID > 0 && account.ID > 0 && account.Proxy.AccountID != account.ID {
		return settings, errors.New("IMAP account proxy ownership mismatch")
	}
	ownerID := account.Proxy.AccountID
	if ownerID <= 0 {
		ownerID = account.ID
	}
	decryptField := func(field, ciphertext string) (string, error) {
		if f.ProxyAccountDecrypt != nil && (ownerID > 0 || f.ProxyDecrypt == nil) {
			return f.ProxyAccountDecrypt(ownerID, field, ciphertext)
		}
		return f.ProxyDecrypt(ciphertext)
	}
	endpoint, err := decryptField("endpoint", account.Proxy.EndpointCiphertext)
	if err != nil {
		return settings, fmt.Errorf("decrypt IMAP account proxy: %w", err)
	}
	upstream := ""
	if account.Proxy.UpstreamCiphertext != "" {
		upstream, err = decryptField("upstream", account.Proxy.UpstreamCiphertext)
		if err != nil {
			return settings, fmt.Errorf("decrypt IMAP upstream proxy: %w", err)
		}
	}
	proxy := netproxy.Config{Endpoint: endpoint, Upstream: upstream}
	if err := proxy.Validate(); err != nil {
		return settings, fmt.Errorf("invalid account proxy settings: %w", err)
	}
	settings.proxy = &proxy
	settings.proxyFromDefault = false
	return settings, nil
}

func (settings fetchSettings) dialContext(ctx context.Context, address string) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, settings.timeout)
	defer cancel()
	if proxy := settings.effectiveProxy(address); proxy != nil {
		return proxy.DialContext(dialCtx, "tcp", address)
	}
	return netproxy.GuardedIMAPDirectDialContext(dialCtx, "tcp", address)
}

func (f *Fetcher) settings() fetchSettings {
	settings := fetchSettings{
		timeout:                  defaultIMAPTimeout,
		maxAliases:               defaultMaxAliases,
		maxCandidates:            defaultMaxCandidates,
		maxIncrementalCandidates: defaultMaxIncrementalCandidates,
		maxHeaderBytes:           defaultMaxHeaderBytes,
		maxMessageBytes:          defaultMaxMessageBytes,
		maxBodyBytes:             defaultMaxBodyBytes,
		now:                      time.Now,
		activeRecentWindow:       15 * time.Minute,
	}
	if f == nil {
		settings.maxParsedMessageBytes = settings.maxBodyBytes + defaultMetadataResultBytes
		return settings
	}
	settings.nativeObservers = &f.nativeObservers
	settings.pool = &f.connections
	settings.junkCache = &f.junkCache
	settings.egressGuard = f.currentEgressGuard()
	settings.egressPacer = f.currentEgressPacer()
	if f.IMAPTimeout > 0 {
		settings.timeout = f.IMAPTimeout
	}
	if f.MaxAliases > 0 {
		settings.maxAliases = min(f.MaxAliases, domain.MaxEnabledAliasesPerAccount)
	}
	if f.MaxCandidates > 0 {
		settings.maxCandidates = min(f.MaxCandidates, defaultMaxCandidates)
	}
	if f.MaxIncrementalCandidates > 0 {
		settings.maxIncrementalCandidates = min(f.MaxIncrementalCandidates, maxIncrementalCandidates)
	}
	if f.MaxHeaderBytes > 0 {
		settings.maxHeaderBytes = f.MaxHeaderBytes
	}
	if f.MaxMessageBytes > 0 {
		settings.maxMessageBytes = min(f.MaxMessageBytes, defaultMaxMessageBytes)
	}
	if f.MaxBodyBytes > 0 {
		settings.maxBodyBytes = f.MaxBodyBytes
	}
	settings.maxParsedMessageBytes = settings.maxBodyBytes + defaultMetadataResultBytes
	if f.MaxParsedMessageBytes > 0 {
		settings.maxParsedMessageBytes = f.MaxParsedMessageBytes
	}
	if settings.maxParsedMessageBytes < parsedMessageBaseBytes {
		settings.maxParsedMessageBytes = parsedMessageBaseBytes
	}
	settings.allowWeakRecipientHeaders = f.AllowWeakRecipientHeaders
	settings.cnIMAPDirect = f.cnIMAPDirectEnabled()
	settings.archiveTempDir = strings.TrimSpace(f.ArchiveTempDir)
	if f.ActiveRecentWindow > 0 {
		settings.activeRecentWindow = f.ActiveRecentWindow
	}
	if f.now != nil {
		settings.now = f.now
	}
	return settings
}

func prepareAliases(account domain.Account, aliases []domain.Alias, maxAliases int) (map[string][]int64, error) {
	byAddress := make(map[string][]int64)
	seenIDs := make(map[int64]struct{})
	// The fixed capacity belongs to the iCloud Hide My Email workflow. Custom
	// mailboxes deliberately have no cumulative alias limit, so their complete
	// enabled set must remain routable after it grows beyond that capacity.
	limitEnabledAliases := domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeCustom
	for _, alias := range aliases {
		if !alias.Enabled {
			continue
		}
		if alias.AccountID != account.ID {
			return nil, fmt.Errorf("%w: alias %d", ErrAliasAccountMismatch, alias.ID)
		}
		if alias.ID <= 0 {
			return nil, fmt.Errorf("%w: missing ID", ErrInvalidAlias)
		}
		if _, exists := seenIDs[alias.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate ID %d", ErrInvalidAlias, alias.ID)
		}
		if limitEnabledAliases && maxAliases > 0 && len(seenIDs) >= maxAliases {
			return nil, ErrTooManyAliases
		}
		seenIDs[alias.ID] = struct{}{}
		address, ok := normalizeAliasAddress(alias.Address)
		if !ok {
			return nil, fmt.Errorf("%w: alias %d address", ErrInvalidAlias, alias.ID)
		}
		byAddress[address] = append(byAddress[address], alias.ID)
	}
	return byAddress, nil
}

func accountEndpoint(account domain.Account) (host, address, username string, err error) {
	if strings.TrimSpace(account.IMAPHost) == "" {
		account.IMAPHost = domain.DefaultIMAPHost
	}
	if account.IMAPPort == 0 {
		account.IMAPPort = domain.DefaultIMAPPort
	}
	var port int
	host, port, err = domain.NormalizeIMAPEndpoint(account.IMAPHost, account.IMAPPort)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrInvalidIMAPConfig, err)
	}
	username = strings.TrimSpace(account.IMAPUsername)
	if username == "" {
		username = strings.TrimSpace(account.Email)
	}
	if username == "" {
		return "", "", "", fmt.Errorf("%w: empty username", ErrInvalidIMAPConfig)
	}
	return host, net.JoinHostPort(host, strconv.Itoa(port)), username, nil
}

func validateIMAPAccount(account domain.Account, password string) error {
	if !account.Enabled {
		return ErrAccountDisabled
	}
	if password == "" && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		return fmt.Errorf("%w: empty password", ErrInvalidIMAPConfig)
	}
	return nil
}
