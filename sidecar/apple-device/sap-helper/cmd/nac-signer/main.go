package main

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"howett.net/plist"

	"sidecar-sap-helper/internal/nacpure"
	"sidecar-sap-helper/internal/sap"
	"sidecar-sap-helper/internal/sap/machimage"
	"sidecar-sap-helper/internal/sap/unicorn"
)

const (
	expectedNACBinarySHA1 = "e1181ccad82e6629d52c6a006645ad87ee59bd13"

	offsetNACInit             = uint64(0xB1DB0)
	offsetNACKeyEstablishment = uint64(0xB1DD0)
	offsetNACSign             = uint64(0xB1DF0)

	returnAddress    = uint64(0x0000000100000000)
	nacBase          = uint64(0x0000100000000000)
	shimBase         = uint64(0x0000200000000000)
	shimCodeSize     = uint64(0x0000000000080000)
	shimSize         = uint64(0x0000000000100000)
	shimSlotSize     = uint64(16)
	heapBase         = uint64(0x0000400000000000)
	heapSize         = uint64(64 << 20)
	stackBase        = uint64(0x0000500000000000)
	stackSize        = uint64(8 << 20)
	stackEnd         = stackBase + stackSize
	cfHandleBase     = uint64(0x0000600000000000)
	pageSize         = uint64(0x1000)
	maxGuestTransfer = uint64(32 << 20)

	defaultCertURL   = "https://static.ess.apple.com/identity/validation/cert-1.0.plist"
	defaultIDSBagURL = "https://init.ess.apple.com/WebObjects/VCInit.woa/wa/getBag?ix=3"
	defaultInitURL   = "https://identity.ess.apple.com/WebObjects/TDIdentityService.woa/wa/initializeValidation"

	defaultCertCacheTTL        = 10 * time.Minute
	maxCertCacheEntries        = 64
	maxCertBodyBytes           = int64(2 << 20)
	maxBagBodyBytes            = int64(1 << 20)
	maxCacheRecordBytes        = int64(3<<20) + 4096
	maxNACStdinBytes           = int64(6 << 20)
	defaultWorkerClientCap     = 32
	defaultWorkerMaxConcurrent = 4
	maxWorkerConcurrentCap     = 32
)

type nacRequest struct {
	AccountKey    string            `json:"account_key"`
	NACMode       string            `json:"nac_mode,omitempty"`
	BinaryPath    string            `json:"binary_path"`
	XNULibPath    string            `json:"xnu_lib_path"`
	ProxyURL      string            `json:"proxy_url"`
	ProxyCacheKey string            `json:"proxy_cache_key,omitempty"`
	UserAgent     string            `json:"user_agent,omitempty"`
	OSVersion     string            `json:"os_version,omitempty"`
	Hardware      *nacHardwareJSON  `json:"hardware,omitempty"`
	OABSExport    string            `json:"oabs_export,omitempty"`
	OABSCode      string            `json:"oabs_code,omitempty"`
	HardwarePool  []nacHardwareJSON `json:"hardware_pool,omitempty"`
}

type nacHardwareJSON struct {
	SerialNumber       string `json:"serial_number"`
	DeviceID           string `json:"device_id"`
	PlatformUUID       string `json:"platform_uuid,omitempty"`
	RootDiskUUID       string `json:"root_disk_uuid,omitempty"`
	IdentityVersion    int    `json:"identity_version"`
	ProductName        string `json:"product_name"`
	BoardID            string `json:"board_id"`
	OSBuild            string `json:"os_build"`
	OSVersion          string `json:"os_version,omitempty"`
	UserAgent          string `json:"user_agent,omitempty"`
	MACAddressHex      string `json:"mac_address_hex"`
	MLB                string `json:"mlb"`
	ROMHex             string `json:"rom_hex"`
	SerialEncHex       string `json:"serial_enc_hex,omitempty"`
	PlatformUUIDEncHex string `json:"platform_uuid_enc_hex,omitempty"`
	RootDiskUUIDEncHex string `json:"root_disk_uuid_enc_hex,omitempty"`
	ROMEncHex          string `json:"rom_enc_hex,omitempty"`
	MLBEncHex          string `json:"mlb_enc_hex,omitempty"`
	OABSExport         string `json:"oabs_export,omitempty"`
	OABSCode           string `json:"oabs_code,omitempty"`
}

type nacResponse struct {
	Available      bool   `json:"available"`
	Reason         string `json:"reason,omitempty"`
	Engine         string `json:"engine,omitempty"`
	HardwareSource string `json:"hardware_source,omitempty"`
	ValidationB64  string `json:"validation_b64,omitempty"`
	ProductName    string `json:"product_name,omitempty"`
	BoardID        string `json:"board_id,omitempty"`
	OSBuild        string `json:"os_build,omitempty"`
	SerialNumber   string `json:"serial_number,omitempty"`
	PlatformUUID   string `json:"platform_uuid,omitempty"`
}

type resolvedHardware struct {
	ProductName     string
	BoardID         string
	OSBuild         string
	Serial          string
	PlatformUUID    string
	RootDiskUUID    string
	MLB             string
	MAC             [6]byte
	ROM             []byte
	SerialEnc       []byte
	PlatformUUIDEnc []byte
	RootDiskUUIDEnc []byte
	ROMEnc          []byte
	MLBEnc          []byte
}

type resolvedHardwareResult struct {
	Hardware      resolvedHardware
	Source        string // "account_xnu" | "oabs_export" | "shared_pool"
	OABSUserAgent string
	OABSOSVersion string
}

type nacReasonError struct {
	Code string
}

func (e *nacReasonError) Error() string {
	return e.Code
}

var unavailableReasonCodes = map[string]struct{}{
	"nac_mode_invalid":             {},
	"nac_asset_not_mounted":        {},
	"nac_binary_hash_mismatch":     {},
	"nac_hardware_required":        {},
	"nac_hardware_enc_unavailable": {},
	"nac_oabs_code_required":       {},
	"nac_oabs_invalid":             {},
	"nac_oabs_shared_disabled":     {},
}

var safeStderrCodes = map[string]struct{}{
	"nac_stdin_read_failed":        {},
	"nac_stdin_too_large":          {},
	"nac_invalid_request_json":     {},
	"nac_mode_invalid":             {},
	"nac_asset_not_mounted":        {},
	"nac_binary_hash_mismatch":     {},
	"nac_hardware_required":        {},
	"nac_hardware_enc_unavailable": {},
	"nac_oabs_code_required":       {},
	"nac_oabs_invalid":             {},
	"nac_oabs_shared_disabled":     {},
	"nac_xnu_encrypt_failed":       {},
	"nac_proxy_config_failed":      {},
	"nac_cert_fetch_failed":        {},
	"nac_request_blob_failed":      {},
	"nac_session_init_failed":      {},
	"nac_key_establish_failed":     {},
	"nac_mint_failed":              {},
	"nac_native_open_failed":       {},
	"nac_native_init_failed":       {},
	"nac_native_establish_failed":  {},
	"nac_native_sign_failed":       {},
	"nac_worker_busy":              {},
	"nac_pool_closed":              {},
	"nac_helper_failed":            {},
}

func isUnavailableReasonCode(code string) bool {
	_, ok := unavailableReasonCodes[code]
	return ok
}

func sanitizeSafeErrorCode(raw string) string {
	clean := strings.TrimSpace(raw)
	if _, ok := safeStderrCodes[clean]; ok {
		return clean
	}
	for _, tok := range strings.Fields(strings.NewReplacer(":", " ", ",", " ").Replace(clean)) {
		if _, ok := safeStderrCodes[tok]; ok {
			return tok
		}
	}
	return "nac_helper_failed"
}

func writeSafeStderr(w io.Writer, code string) {
	if w == nil {
		return
	}
	if _, ok := safeStderrCodes[code]; !ok {
		code = "nac_helper_failed"
	}
	_, _ = fmt.Fprintln(w, code)
}

func resolveNACMode(reqMode string) (string, error) {
	raw := strings.TrimSpace(reqMode)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("SIDECAR_NAC_MODE"))
	}
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("SIDECAR_NAC_ENGINE"))
	}
	if raw == "" {
		return "pure", nil
	}
	switch strings.ToLower(raw) {
	case "pure":
		return "pure", nil
	case "native", "legacy":
		return "native", nil
	case "auto":
		return "auto", nil
	default:
		return "", &nacReasonError{Code: "nac_mode_invalid"}
	}
}

func resolveNACBinaryPath(reqBinPath string) string {
	binPath := strings.TrimSpace(reqBinPath)
	if binPath == "" {
		binPath = strings.TrimSpace(os.Getenv("NAC_BINARY_PATH"))
	}
	if binPath == "" {
		binPath = strings.TrimSpace(os.Getenv("SIDECAR_NAC_BINARY_PATH"))
	}
	return binPath
}

func selectNACEngine(mode, binPath string) string {
	switch mode {
	case "pure":
		return "pure"
	case "native":
		return "native"
	default:
		if binPath != "" {
			if st, err := os.Stat(binPath); err == nil && !st.IsDir() {
				return "native"
			}
		}
		return "pure"
	}
}

func (h resolvedHardware) toPureHardware() *nacpure.HardwareConfig {
	return &nacpure.HardwareConfig{
		ProductName:     h.ProductName,
		OSBuildNumber:   h.OSBuild,
		PlatformSerial:  h.Serial,
		PlatformUUID:    h.PlatformUUID,
		RootDiskUUID:    h.RootDiskUUID,
		BoardID:         h.BoardID,
		MACAddress:      append([]byte(nil), h.MAC[:]...),
		ROM:             append([]byte(nil), h.ROM...),
		MLB:             h.MLB,
		SerialEnc:       append([]byte(nil), h.SerialEnc...),
		PlatformUUIDEnc: append([]byte(nil), h.PlatformUUIDEnc...),
		RootDiskUUIDEnc: append([]byte(nil), h.RootDiskUUIDEnc...),
		ROMEnc:          append([]byte(nil), h.ROMEnc...),
		MLBEnc:          append([]byte(nil), h.MLBEnc...),
	}
}

func resolvedHardwareFromPure(cfg *nacpure.HardwareConfig) (resolvedHardware, error) {
	if cfg == nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_oabs_invalid"}
	}
	if err := cfg.Validate(); err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_oabs_invalid"}
	}
	var hw resolvedHardware
	hw.ProductName = strings.TrimSpace(cfg.ProductName)
	hw.BoardID = strings.TrimSpace(cfg.BoardID)
	hw.OSBuild = strings.TrimSpace(cfg.OSBuildNumber)
	hw.Serial = strings.TrimSpace(cfg.PlatformSerial)
	hw.PlatformUUID = strings.TrimSpace(cfg.PlatformUUID)
	hw.RootDiskUUID = strings.TrimSpace(cfg.RootDiskUUID)
	hw.MLB = strings.TrimSpace(cfg.MLB)
	copy(hw.MAC[:], cfg.MACAddress)
	hw.ROM = append([]byte(nil), cfg.ROM...)
	hw.SerialEnc = append([]byte(nil), cfg.SerialEnc...)
	hw.PlatformUUIDEnc = append([]byte(nil), cfg.PlatformUUIDEnc...)
	hw.RootDiskUUIDEnc = append([]byte(nil), cfg.RootDiskUUIDEnc...)
	hw.ROMEnc = append([]byte(nil), cfg.ROMEnc...)
	hw.MLBEnc = append([]byte(nil), cfg.MLBEnc...)
	return hw, nil
}

type nacRuntimeOptions struct {
	HTTPClient    *http.Client
	ProxyKey      string
	CertCache     *certBagCache
	CertURL       string
	IDSBagURL     string
	InitURL       string
	LoadEncryptor func() (func([]byte) ([17]byte, error), bool)
	Stderr        io.Writer
	BinaryCache   *nacBinaryCache
	XNUCache      *nacXNUCache
	ClientPool    *nacClientPool
}

type fileStatFingerprint struct {
	dev     uint64
	ino     uint64
	size    int64
	modNano int64
}

func statFingerprint(info os.FileInfo) fileStatFingerprint {
	fp := fileStatFingerprint{
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		fp.dev = uint64(st.Dev)
		fp.ino = uint64(st.Ino)
	}
	return fp
}

type cachedNACBinary struct {
	fp  fileStatFingerprint
	raw []byte
}

type nacBinaryCache struct {
	mu      sync.Mutex
	entries map[string]cachedNACBinary
}

func newNACBinaryCache() *nacBinaryCache {
	return &nacBinaryCache{entries: make(map[string]cachedNACBinary)}
}

func (c *nacBinaryCache) loadVerified(binPath string) ([]byte, string) {
	clean := filepath.Clean(strings.TrimSpace(binPath))
	if clean == "" || clean == "." {
		return nil, "nac_asset_not_mounted"
	}
	info, err := os.Stat(clean)
	if err != nil || info.IsDir() {
		return nil, "nac_asset_not_mounted"
	}
	fp := statFingerprint(info)

	c.mu.Lock()
	if cached, ok := c.entries[clean]; ok && cached.fp == fp {
		raw := cached.raw
		c.mu.Unlock()
		return raw, ""
	}
	c.mu.Unlock()

	raw, err := os.ReadFile(clean)
	if err != nil {
		return nil, "nac_asset_not_mounted"
	}
	sum := sha1.Sum(raw)
	if hex.EncodeToString(sum[:]) != expectedNACBinarySHA1 {
		return nil, "nac_binary_hash_mismatch"
	}
	// Verify Mach-O parseability once before caching in memory.
	if _, err := machimage.Open("IMDAppleServices", raw); err != nil {
		return nil, "nac_native_open_failed"
	}
	if postInfo, statErr := os.Stat(clean); statErr == nil && !postInfo.IsDir() {
		fp = statFingerprint(postInfo)
	}

	c.mu.Lock()
	if len(c.entries) >= 8 {
		clear(c.entries)
	}
	c.entries[clean] = cachedNACBinary{fp: fp, raw: raw}
	c.mu.Unlock()
	return raw, ""
}

type cachedXNUEncryptor struct {
	fp      fileStatFingerprint
	enc     func([]byte) ([17]byte, error)
	closeFn func()
}

type nacXNUCache struct {
	mu      sync.Mutex
	closed  bool
	entries map[string]cachedXNUEncryptor
	retired []func()
}

func newNACXNUCache() *nacXNUCache {
	return &nacXNUCache{entries: make(map[string]cachedXNUEncryptor)}
}

func (c *nacXNUCache) load(libPath string) (func([]byte) ([17]byte, error), bool) {
	clean := filepath.Clean(strings.TrimSpace(libPath))
	if clean == "" || clean == "." {
		return nil, false
	}
	info, err := os.Lstat(clean)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(os.Getenv("SIDECAR_NAC_XNU_LIB_SHA256")))
	key := clean + "\x00" + expectedSHA
	fp := statFingerprint(info)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, false
	}
	if cached, ok := c.entries[key]; ok && cached.fp == fp {
		enc := cached.enc
		c.mu.Unlock()
		return enc, true
	}
	c.mu.Unlock()

	enc, closeFn, ok := loadXNUEncryptor(clean)
	if !ok {
		return nil, false
	}
	if postInfo, statErr := os.Lstat(clean); statErr == nil && postInfo.Mode().IsRegular() {
		fp = statFingerprint(postInfo)
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		if closeFn != nil {
			closeFn()
		}
		return nil, false
	}
	if prev, exists := c.entries[key]; exists && prev.closeFn != nil {
		// Defer dlclose until worker shutdown so in-flight cEncrypt calls remain safe.
		c.retired = append(c.retired, prev.closeFn)
	}
	c.entries[key] = cachedXNUEncryptor{fp: fp, enc: enc, closeFn: closeFn}
	c.mu.Unlock()
	return enc, true
}

func (c *nacXNUCache) closeAll() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	var closers []func()
	for _, entry := range c.entries {
		if entry.closeFn != nil {
			closers = append(closers, entry.closeFn)
		}
	}
	clear(c.entries)
	closers = append(closers, c.retired...)
	c.retired = nil
	c.mu.Unlock()
	for _, fn := range closers {
		fn()
	}
}

type nacClientEntry struct {
	key    string
	client *http.Client
}

type nacClientPool struct {
	mu      sync.Mutex
	closed  bool
	maxSize int
	order   *list.List
	items   map[string]*list.Element
}

func newNACClientPool(maxSize int) *nacClientPool {
	if maxSize <= 0 {
		maxSize = defaultWorkerClientCap
	}
	return &nacClientPool{
		maxSize: maxSize,
		order:   list.New(),
		items:   make(map[string]*list.Element),
	}
}

func (p *nacClientPool) get(rawProxy, explicitCacheKey string) (*http.Client, string, error) {
	effectiveProxy := resolveEffectiveProxy(rawProxy)
	cacheKey := strings.TrimSpace(explicitCacheKey)
	if cacheKey == "" {
		cacheKey = effectiveProxy
	}
	normProxyKey := normalizeProxyCacheKey(cacheKey)
	// Isolate HTTP connection pools by both normalized proxy_cache_key AND actual dial endpoint
	// so distinct upstream identities never share sockets and rotated loopback bridge ports reconnect cleanly.
	poolKey := normProxyKey + "\x00" + effectiveProxy

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, "", errors.New("nac client pool closed")
	}
	if elem, ok := p.items[poolKey]; ok {
		p.order.MoveToFront(elem)
		client := elem.Value.(*nacClientEntry).client
		p.mu.Unlock()
		return client, normProxyKey, nil
	}
	p.mu.Unlock()

	client, _, err := buildHTTPClientWithProxyKey(effectiveProxy)
	if err != nil {
		return nil, "", err
	}

	var evicted []*http.Client
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		client.CloseIdleConnections()
		return nil, "", errors.New("nac client pool closed")
	}
	if elem, ok := p.items[poolKey]; ok {
		p.order.MoveToFront(elem)
		existing := elem.Value.(*nacClientEntry).client
		p.mu.Unlock()
		client.CloseIdleConnections()
		return existing, normProxyKey, nil
	}
	elem := p.order.PushFront(&nacClientEntry{key: poolKey, client: client})
	p.items[poolKey] = elem
	for p.order.Len() > p.maxSize {
		back := p.order.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*nacClientEntry)
		delete(p.items, ent.key)
		p.order.Remove(back)
		evicted = append(evicted, ent.client)
	}
	p.mu.Unlock()

	for _, old := range evicted {
		old.CloseIdleConnections()
	}
	return client, normProxyKey, nil
}

func (p *nacClientPool) closeAll() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	var clients []*http.Client
	for _, elem := range p.items {
		clients = append(clients, elem.Value.(*nacClientEntry).client)
	}
	clear(p.items)
	p.order.Init()
	p.mu.Unlock()
	for _, client := range clients {
		client.CloseIdleConnections()
	}
}

type nacWorkerState struct {
	certCache  *certBagCache
	clientPool *nacClientPool
	binCache   *nacBinaryCache
	xnuCache   *nacXNUCache
	maxConc    int
}

func configuredNACWorkerConcurrency() int {
	raw := strings.TrimSpace(os.Getenv("SIDECAR_NAC_MAX_CONCURRENCY"))
	if raw == "" {
		return defaultWorkerMaxConcurrent
	}
	val, err := strconv.Atoi(raw)
	if err != nil || val < 1 {
		return defaultWorkerMaxConcurrent
	}
	if val > maxWorkerConcurrentCap {
		return maxWorkerConcurrentCap
	}
	return val
}

func newNACWorkerState() *nacWorkerState {
	return &nacWorkerState{
		certCache:  newCertBagCache(defaultCertCacheDir(), configuredCertCacheTTL()),
		clientPool: newNACClientPool(defaultWorkerClientCap),
		binCache:   newNACBinaryCache(),
		xnuCache:   newNACXNUCache(),
		maxConc:    configuredNACWorkerConcurrency(),
	}
}

func (s *nacWorkerState) close() {
	if s == nil {
		return
	}
	if s.clientPool != nil {
		s.clientPool.closeAll()
	}
	if s.xnuCache != nil {
		s.xnuCache.closeAll()
	}
}

type nacRPCRequest struct {
	ID        int64  `json:"id"`
	Op        string `json:"op,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
	nacRequest
}

type nacRPCResponse struct {
	ID             int64  `json:"id,omitempty"`
	Ready          bool   `json:"ready,omitempty"`
	OK             bool   `json:"ok,omitempty"`
	Error          string `json:"error,omitempty"`
	Available      *bool  `json:"available,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Engine         string `json:"engine,omitempty"`
	HardwareSource string `json:"hardware_source,omitempty"`
	ValidationB64  string `json:"validation_b64,omitempty"`
	ProductName    string `json:"product_name,omitempty"`
	BoardID        string `json:"board_id,omitempty"`
	OSBuild        string `json:"os_build,omitempty"`
	SerialNumber   string `json:"serial_number,omitempty"`
	PlatformUUID   string `json:"platform_uuid,omitempty"`
}

func writeOutput(resp nacResponse) {
	enc, _ := json.Marshal(resp)
	_, _ = os.Stdout.Write(append(enc, '\n'))
}

func writeRPCJSON(w *bufio.Writer, resp nacRPCResponse) {
	raw, _ := json.Marshal(resp)
	_, _ = w.Write(raw)
	_ = w.WriteByte('\n')
	_ = w.Flush()
}

func serveNACWorker(in io.Reader, outWriter io.Writer, state *nacWorkerState, baseOpts *nacRuntimeOptions) {
	if state == nil {
		state = newNACWorkerState()
		defer state.close()
	}
	out := bufio.NewWriterSize(outWriter, 32768)
	var writeMu sync.Mutex
	reply := func(resp nacRPCResponse) {
		writeMu.Lock()
		defer writeMu.Unlock()
		writeRPCJSON(out, resp)
	}
	reply(nacRPCResponse{Ready: true})

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()

	maxConc := state.maxConc
	if maxConc < 1 {
		maxConc = defaultWorkerMaxConcurrent
	}
	slots := make(chan struct{}, maxConc)
	pending := make(chan struct{}, max(maxConc*4, 32))

	var jobs sync.WaitGroup
	defer jobs.Wait()

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), int(maxNACStdinBytes)+64*1024)
	for scanner.Scan() {
		rawLine := bytes.TrimSpace(scanner.Bytes())
		if len(rawLine) == 0 {
			continue
		}
		var req nacRPCRequest
		if err := json.Unmarshal(rawLine, &req); err != nil {
			reply(nacRPCResponse{OK: false, Error: "nac_invalid_request_json"})
			continue
		}
		if req.Op == "shutdown" {
			cancelRun()
			jobs.Wait()
			reply(nacRPCResponse{ID: req.ID, OK: true})
			return
		}
		select {
		case pending <- struct{}{}:
		default:
			reply(nacRPCResponse{ID: req.ID, OK: false, Error: "nac_worker_busy"})
			continue
		}
		jobs.Add(1)
		go func(req nacRPCRequest) {
			defer jobs.Done()
			defer func() { <-pending }()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-runCtx.Done():
				reply(nacRPCResponse{ID: req.ID, OK: false, Error: "nac_pool_closed"})
				return
			}

			timeout := 35 * time.Second
			if req.TimeoutMS > 0 {
				ms := req.TimeoutMS
				if ms < 100 {
					ms = 100
				} else if ms > 60000 {
					ms = 60000
				}
				timeout = time.Duration(ms) * time.Millisecond
			}
			reqCtx, cancel := context.WithTimeout(runCtx, timeout)
			defer cancel()

			var stderrBuf bytes.Buffer
			callOpts := nacRuntimeOptions{
				CertCache:   state.certCache,
				BinaryCache: state.binCache,
				XNUCache:    state.xnuCache,
				ClientPool:  state.clientPool,
				Stderr:      &stderrBuf,
			}
			if baseOpts != nil {
				if baseOpts.HTTPClient != nil {
					callOpts.HTTPClient = baseOpts.HTTPClient
					callOpts.ProxyKey = baseOpts.ProxyKey
				}
				if baseOpts.CertCache != nil {
					callOpts.CertCache = baseOpts.CertCache
				}
				if baseOpts.CertURL != "" {
					callOpts.CertURL = baseOpts.CertURL
				}
				if baseOpts.IDSBagURL != "" {
					callOpts.IDSBagURL = baseOpts.IDSBagURL
				}
				if baseOpts.InitURL != "" {
					callOpts.InitURL = baseOpts.InitURL
				}
				if baseOpts.LoadEncryptor != nil {
					callOpts.LoadEncryptor = baseOpts.LoadEncryptor
				}
			}

			resp, code := executeRequest(reqCtx, req.nacRequest, &callOpts)
			if code != 0 {
				errCode := sanitizeSafeErrorCode(stderrBuf.String())
				if runCtx.Err() != nil {
					errCode = "nac_pool_closed"
				}
				reply(nacRPCResponse{ID: req.ID, OK: false, Error: errCode})
				return
			}
			avail := resp.Available
			reply(nacRPCResponse{
				ID:             req.ID,
				OK:             true,
				Available:      &avail,
				Reason:         resp.Reason,
				Engine:         resp.Engine,
				HardwareSource: resp.HardwareSource,
				ValidationB64:  resp.ValidationB64,
				ProductName:    resp.ProductName,
				BoardID:        resp.BoardID,
				OSBuild:        resp.OSBuild,
				SerialNumber:   resp.SerialNumber,
				PlatformUUID:   resp.PlatformUUID,
			})
		}(req)
	}
	if err := scanner.Err(); err != nil {
		reply(nacRPCResponse{OK: false, Error: "nac_stdin_read_failed"})
	}
	cancelRun()
}

func runWorker() int {
	state := newNACWorkerState()
	defer state.close()
	serveNACWorker(os.Stdin, os.Stdout, state, nil)
	return 0
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--worker" {
		os.Exit(runWorker())
	}
	os.Exit(run())
}

func readNACRequest(r io.Reader) (nacRequest, string) {
	rawIn, err := io.ReadAll(io.LimitReader(r, maxNACStdinBytes+1))
	if err != nil {
		return nacRequest{}, "nac_stdin_read_failed"
	}
	if int64(len(rawIn)) > maxNACStdinBytes {
		return nacRequest{}, "nac_stdin_too_large"
	}
	var req nacRequest
	if trimmed := bytes.TrimSpace(rawIn); len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return nacRequest{}, "nac_invalid_request_json"
		}
	}
	return req, ""
}

func run() int {
	req, errCode := readNACRequest(os.Stdin)
	if errCode != "" {
		writeSafeStderr(os.Stderr, errCode)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	resp, code := executeRequest(ctx, req, &nacRuntimeOptions{
		Stderr: os.Stderr,
	})
	if code == 0 {
		writeOutput(resp)
	}
	return code
}

func executeRequest(ctx context.Context, req nacRequest, opts *nacRuntimeOptions) (nacResponse, int) {
	stderrW := io.Writer(os.Stderr)
	if opts != nil && opts.Stderr != nil {
		stderrW = opts.Stderr
	}

	mode, err := resolveNACMode(req.NACMode)
	if err != nil {
		return nacResponse{Available: false, Reason: "nac_mode_invalid"}, 0
	}
	binPath := resolveNACBinaryPath(req.BinaryPath)
	engine := selectNACEngine(mode, binPath)

	var rawBin []byte
	if engine == "native" {
		if binPath == "" {
			return nacResponse{Available: false, Reason: "nac_asset_not_mounted", Engine: "native"}, 0
		}
		if opts != nil && opts.BinaryCache != nil {
			var loadReason string
			rawBin, loadReason = opts.BinaryCache.loadVerified(binPath)
			if loadReason != "" {
				if isUnavailableReasonCode(loadReason) {
					return nacResponse{Available: false, Reason: loadReason, Engine: "native"}, 0
				}
				writeSafeStderr(stderrW, loadReason)
				return nacResponse{}, 1
			}
		} else {
			rawBin, err = os.ReadFile(binPath)
			if err != nil {
				return nacResponse{Available: false, Reason: "nac_asset_not_mounted", Engine: "native"}, 0
			}
			sum := sha1.Sum(rawBin)
			if hex.EncodeToString(sum[:]) != expectedNACBinarySHA1 {
				return nacResponse{Available: false, Reason: "nac_binary_hash_mismatch", Engine: "native"}, 0
			}
		}
	}

	var xnuPath string
	if engine == "native" {
		// Never trust untrusted stdin xnu_lib_path for dlopen; only use trusted
		// operator environment or the directory containing the verified native binary.
		xnuPath = strings.TrimSpace(os.Getenv("SIDECAR_NAC_XNU_LIB_PATH"))
		if xnuPath == "" && binPath != "" {
			xnuPath = filepath.Join(filepath.Dir(binPath), "libxnu_io_enc.so")
		}
	}

	var releaseXNU func()
	defer func() {
		if releaseXNU != nil {
			releaseXNU()
		}
	}()
	loadEnc := func() (func([]byte) ([17]byte, error), bool) {
		if opts != nil && opts.LoadEncryptor != nil {
			return opts.LoadEncryptor()
		}
		if engine == "pure" {
			return nil, false
		}
		if opts != nil && opts.XNUCache != nil {
			return opts.XNUCache.load(xnuPath)
		}
		enc, closeLib, ok := loadXNUEncryptor(xnuPath)
		releaseXNU = closeLib
		return enc, ok
	}

	hwRes, err := resolveHardwareForRequest(&req, loadEnc)
	if err != nil {
		var reasonErr *nacReasonError
		if errors.As(err, &reasonErr) {
			if isUnavailableReasonCode(reasonErr.Code) {
				return nacResponse{Available: false, Reason: reasonErr.Code, Engine: engine}, 0
			}
			writeSafeStderr(stderrW, reasonErr.Code)
			return nacResponse{}, 1
		}
		writeSafeStderr(stderrW, "nac_hardware_enc_unavailable")
		return nacResponse{}, 1
	}

	hw := hwRes.Hardware
	if engine == "pure" {
		if err := hw.toPureHardware().Validate(); err != nil {
			reason := "nac_hardware_enc_unavailable"
			if hwRes.Source == "oabs_export" {
				reason = "nac_oabs_invalid"
			}
			return nacResponse{Available: false, Reason: reason, Engine: engine}, 0
		}
	}

	reqUA := req.UserAgent
	reqOSVer := req.OSVersion
	if req.Hardware != nil {
		if strings.TrimSpace(reqUA) == "" {
			reqUA = req.Hardware.UserAgent
		}
		if strings.TrimSpace(reqOSVer) == "" {
			reqOSVer = req.Hardware.OSVersion
		}
	}
	if strings.TrimSpace(reqUA) == "" {
		reqUA = hwRes.OABSUserAgent
	}
	if strings.TrimSpace(reqOSVer) == "" {
		reqOSVer = hwRes.OABSOSVersion
	}
	userAgent := resolveNACUserAgent(reqUA, reqOSVer, hw.OSBuild)

	var (
		httpClient        *http.Client
		effectiveProxyKey string
		closeClient       bool
	)
	if opts != nil && opts.HTTPClient != nil {
		httpClient = opts.HTTPClient
		effectiveProxyKey = opts.ProxyKey
	} else if opts != nil && opts.ClientPool != nil {
		httpClient, effectiveProxyKey, err = opts.ClientPool.get(req.ProxyURL, req.ProxyCacheKey)
		if err != nil {
			writeSafeStderr(stderrW, "nac_proxy_config_failed")
			return nacResponse{}, 1
		}
	} else {
		httpClient, effectiveProxyKey, err = buildHTTPClientWithProxyKey(req.ProxyURL)
		if err != nil {
			writeSafeStderr(stderrW, "nac_proxy_config_failed")
			return nacResponse{}, 1
		}
		closeClient = true
	}
	if closeClient {
		defer httpClient.CloseIdleConnections()
	}
	if explicitCacheKey := strings.TrimSpace(req.ProxyCacheKey); explicitCacheKey != "" {
		effectiveProxyKey = normalizeProxyCacheKey(explicitCacheKey)
	} else {
		effectiveProxyKey = normalizeProxyCacheKey(effectiveProxyKey)
	}

	certURL := defaultCertURL
	bagURL := defaultIDSBagURL
	fallbackInitURL := defaultInitURL
	var certCache *certBagCache
	if opts != nil {
		if opts.CertURL != "" {
			certURL = opts.CertURL
		}
		if opts.IDSBagURL != "" {
			bagURL = opts.IDSBagURL
		}
		if opts.InitURL != "" {
			fallbackInitURL = opts.InitURL
		}
		certCache = opts.CertCache
	}
	if certCache == nil && (opts == nil || opts.HTTPClient == nil) {
		certCache = newCertBagCache(defaultCertCacheDir(), configuredCertCacheTTL())
	}

	certBytes, initURL, err := fetchValidationCertWithCache(
		ctx,
		httpClient,
		effectiveProxyKey,
		userAgent,
		certCache,
		certURL,
		bagURL,
		fallbackInitURL,
	)
	if err != nil {
		writeSafeStderr(stderrW, "nac_cert_fetch_failed")
		return nacResponse{}, 1
	}

	if engine == "pure" {
		blob, seed16, err := nacpure.BuildRequestBlob(certBytes, nil, nil)
		if err != nil {
			writeSafeStderr(stderrW, "nac_request_blob_failed")
			return nacResponse{}, 1
		}
		sessionInfoBytes, err := fetchSessionInfo(ctx, httpClient, initURL, blob, userAgent)
		if err != nil {
			writeSafeStderr(stderrW, "nac_session_init_failed")
			return nacResponse{}, 1
		}
		est, err := nacpure.EstablishKeys(sessionInfoBytes, seed16)
		if err != nil {
			writeSafeStderr(stderrW, "nac_key_establish_failed")
			return nacResponse{}, 1
		}
		stamp517, err := nacpure.Mint(est, hw.toPureHardware(), nil)
		if err != nil || len(stamp517) != nacpure.StampBytes {
			writeSafeStderr(stderrW, "nac_mint_failed")
			return nacResponse{}, 1
		}
		return nacResponse{
			Available:      true,
			Engine:         "pure",
			HardwareSource: hwRes.Source,
			ValidationB64:  base64.StdEncoding.EncodeToString(stamp517),
			ProductName:    hw.ProductName,
			BoardID:        hw.BoardID,
			OSBuild:        hw.OSBuild,
			SerialNumber:   hw.Serial,
			PlatformUUID:   hw.PlatformUUID,
		}, 0
	}

	// Native IMDAppleServices + Unicorn engine (never silently falls back to pure).
	if err := nacpure.ValidateCertChain(certBytes); err != nil {
		writeSafeStderr(stderrW, "nac_request_blob_failed")
		return nacResponse{}, 1
	}
	vm, err := openNACMachine(ctx, rawBin, hw)
	if err != nil {
		writeSafeStderr(stderrW, "nac_native_open_failed")
		return nacResponse{}, 1
	}
	defer vm.close()

	ctxPtr, sessionReqBytes, err := vm.nacInit(certBytes)
	if err != nil {
		writeSafeStderr(stderrW, "nac_native_init_failed")
		return nacResponse{}, 1
	}

	sessionInfoBytes, err := fetchSessionInfo(ctx, httpClient, initURL, sessionReqBytes, userAgent)
	if err != nil {
		writeSafeStderr(stderrW, "nac_session_init_failed")
		return nacResponse{}, 1
	}

	if err := vm.nacKeyEstablishment(ctxPtr, sessionInfoBytes); err != nil {
		writeSafeStderr(stderrW, "nac_native_establish_failed")
		return nacResponse{}, 1
	}

	valBytes, err := vm.nacSign(ctxPtr)
	if err != nil {
		writeSafeStderr(stderrW, "nac_native_sign_failed")
		return nacResponse{}, 1
	}

	return nacResponse{
		Available:      true,
		Engine:         "native",
		HardwareSource: hwRes.Source,
		ValidationB64:  base64.StdEncoding.EncodeToString(valBytes),
		ProductName:    hw.ProductName,
		BoardID:        hw.BoardID,
		OSBuild:        hw.OSBuild,
		SerialNumber:   hw.Serial,
		PlatformUUID:   hw.PlatformUUID,
	}, 0
}

func resolveNACUserAgent(userAgent, osVersion, osBuild string) string {
	cleanUA := strings.TrimSpace(userAgent)
	if cleanUA != "" && !strings.ContainsAny(cleanUA, "\r\n\x00") {
		return cleanUA
	}
	cleanOS := strings.TrimSpace(osVersion)
	if cleanOS != "" {
		major := strings.SplitN(cleanOS, ".", 2)[0]
		switch major {
		case "26", "16":
			return "com.apple.iCloudHelper/282 CFNetwork/1600.0.1 Darwin/25.0.0"
		case "15":
			return "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0"
		case "14":
			return "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0"
		case "13":
			return "com.apple.iCloudHelper/282 CFNetwork/1410.1 Darwin/22.6.0"
		}
		if n, err := strconv.Atoi(major); err == nil {
			if n >= 16 {
				return "com.apple.iCloudHelper/282 CFNetwork/1600.0.1 Darwin/25.0.0"
			}
			if n == 15 {
				return "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0"
			}
			if n <= 13 {
				return "com.apple.iCloudHelper/282 CFNetwork/1410.1 Darwin/22.6.0"
			}
		}
	}
	cleanBuild := strings.ToUpper(strings.TrimSpace(osBuild))
	switch {
	case strings.HasPrefix(cleanBuild, "25"):
		return "com.apple.iCloudHelper/282 CFNetwork/1600.0.1 Darwin/25.0.0"
	case strings.HasPrefix(cleanBuild, "24"):
		return "com.apple.iCloudHelper/282 CFNetwork/1568.300.101 Darwin/24.2.0"
	case strings.HasPrefix(cleanBuild, "23"):
		return "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0"
	case strings.HasPrefix(cleanBuild, "22"):
		return "com.apple.iCloudHelper/282 CFNetwork/1410.1 Darwin/22.6.0"
	}
	return "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0"
}

// darwinReleaseForOSBuild maps a macOS build identifier (e.g. "23G93", "24C101", "25A354")
// to its corresponding Darwin kern.osrelease string without hardcoding legacy "22.5.0".
func darwinReleaseForOSBuild(osBuild string) string {
	clean := strings.ToUpper(strings.TrimSpace(osBuild))
	if len(clean) >= 3 {
		i := 0
		for i < len(clean) && clean[i] >= '0' && clean[i] <= '9' {
			i++
		}
		if i >= 2 && i < len(clean) && clean[i] >= 'A' && clean[i] <= 'Z' {
			if major, err := strconv.Atoi(clean[:i]); err == nil && major >= 18 && major <= 40 {
				minor := int(clean[i] - 'A')
				return fmt.Sprintf("%d.%d.0", major, minor)
			}
		}
	}
	return "23.6.0"
}

func resolveEffectiveProxy(rawProxy string) string {
	if p := strings.TrimSpace(rawProxy); p != "" {
		return p
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

func proxyCacheDigestWithSalt(salt []byte, proxyKey string) string {
	norm := strings.TrimSpace(proxyKey)
	if norm == "" {
		norm = "direct"
	}
	if len(salt) > 0 {
		mac := hmac.New(sha256.New, salt)
		_, _ = mac.Write([]byte("nac-cert-bag-v2:"))
		_, _ = mac.Write([]byte(norm))
		return hex.EncodeToString(mac.Sum(nil))
	}
	sum := sha256.Sum256([]byte("nac-cert-bag-v1:" + norm))
	return hex.EncodeToString(sum[:])
}

// normalizeProxyCacheKey strips raw proxy credentials from the cache key and
// avoids ephemeral loopback bridge port collisions/churn when proxy_cache_key
// is not explicitly provided.
func normalizeProxyCacheKey(rawProxy string) string {
	norm := strings.TrimSpace(rawProxy)
	if norm == "" {
		return "direct"
	}
	u, err := url.Parse(norm)
	if err != nil || u.Hostname() == "" {
		sum := sha256.Sum256([]byte("opaque-proxy:" + norm))
		return "opaque:" + hex.EncodeToString(sum[:16])
	}
	host := strings.ToLower(u.Hostname())
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	isLoopback := host == "localhost"
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		isLoopback = true
	}
	if isLoopback {
		// Ephemeral loopback bridges use random localhost ports and random per-lease tokens;
		// collapse only the host/scheme when credentials are absent, or isolate by credential digest.
		if u.User != nil {
			pw, _ := u.User.Password()
			credSum := sha256.Sum256([]byte(u.User.Username() + ":" + pw))
			return fmt.Sprintf("loopback:%s://%s/%s", scheme, host, hex.EncodeToString(credSum[:12]))
		}
		return fmt.Sprintf("loopback:%s://%s", scheme, host)
	}
	if u.User != nil {
		pw, _ := u.User.Password()
		credSum := sha256.Sum256([]byte(u.User.Username() + ":" + pw))
		return fmt.Sprintf("%s://%s:%s#%s", scheme, host, port, hex.EncodeToString(credSum[:12]))
	}
	return fmt.Sprintf("%s://%s:%s", scheme, host, port)
}

var exactTrustedAppleNACHosts = map[string]struct{}{
	"static.ess.apple.com":   {},
	"init.ess.apple.com":     {},
	"identity.ess.apple.com": {},
	"albert.apple.com":       {},
	"gsas.apple.com":         {},
	"gsa.apple.com":          {},
	"idmsa.apple.com":        {},
	"swcdn.apple.com":        {},
	"s.mzstatic.com":         {},
}

var trustedAppleNACDomainSuffixes = []string{
	".ess.apple.com",
	".ips.apple.com",
	".push.apple.com",
	".itunes.apple.com",
	".mzstatic.com",
}

func isTrustedAppleNACHost(rawHost string) bool {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rawHost)), ".")
	if host == "" || net.ParseIP(host) != nil {
		return false
	}
	if _, ok := exactTrustedAppleNACHosts[host]; ok {
		return true
	}
	for _, suffix := range trustedAppleNACDomainSuffixes {
		if strings.HasSuffix(host, suffix) {
			sub := strings.TrimSuffix(host, suffix)
			return sub != "" && !strings.HasPrefix(sub, ".") && !strings.HasSuffix(sub, ".") && !strings.Contains(sub, "..")
		}
	}
	return false
}

func validateAppleNACURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Opaque != "" || u.Fragment != "" {
		return nil, errors.New("untrusted or non-https NAC URL")
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, errors.New("disallowed NAC URL port")
	}
	if !isTrustedAppleNACHost(u.Hostname()) {
		return nil, errors.New("NAC URL host is not in Apple allowlist")
	}
	return u, nil
}

func checkNACRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req == nil || req.URL == nil {
		return errors.New("invalid redirect target")
	}
	if _, err := validateAppleNACURL(req.URL.String()); err != nil {
		return fmt.Errorf("redirect blocked: %w", err)
	}
	return nil
}

func isBlockedDirectNACIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		if v4[0] == 0 {
			return true
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

func dialPublicNACContext(baseDial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid NAC dial target: %w", err)
		}
		if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
			if isBlockedDirectNACIP(ip) {
				return nil, fmt.Errorf("blocked non-public NAC address %s", ip.String())
			}
			return baseDial(ctx, network, addr)
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var publicIPs []net.IP
		for _, a := range addrs {
			if isBlockedDirectNACIP(a.IP) {
				return nil, fmt.Errorf("blocked non-public NAC resolved IP for %s", host)
			}
			publicIPs = append(publicIPs, a.IP)
		}
		if len(publicIPs) == 0 {
			return nil, fmt.Errorf("no public IP resolved for NAC host %s", host)
		}
		var lastErr error
		for _, ip := range publicIPs {
			conn, dialErr := baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

func buildHTTPClientWithProxyKey(rawProxy string) (*http.Client, string, error) {
	effective := resolveEffectiveProxy(rawProxy)
	client, err := sap.NewHTTPClient(effective, 22*time.Second, checkNACRedirect)
	if err != nil {
		return nil, "", err
	}
	if effective == "" {
		if tr, ok := client.Transport.(*http.Transport); ok && tr.DialContext != nil {
			tr.DialContext = dialPublicNACContext(tr.DialContext)
		}
	}
	return client, effective, nil
}

type certBagCacheRecord struct {
	CertB64       string `json:"cert_b64"`
	InitURL       string `json:"init_url"`
	FetchedAtUnix int64  `json:"fetched_at_unix"`
}

type certBagCache struct {
	mu          sync.Mutex
	cacheDir    string
	fallbackDir string
	ttl         time.Duration
	nowFn       func() time.Time
	mem         map[string]certBagCacheRecord
	memSalt     []byte
}

func defaultCertCacheDir() string {
	if base := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); base != "" {
		return filepath.Join(base, "nac-cert-cache")
	}
	if base, err := os.UserCacheDir(); err == nil && strings.TrimSpace(base) != "" {
		return filepath.Join(base, "nac-cert-cache")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("nac-cert-cache-%d", os.Getuid()))
}

func defaultCertCacheFallbackDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("icloud-mail-nac-cache-%d", os.Getuid()))
}

func configuredCertCacheTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("NAC_CERT_CACHE_TTL_SECONDS"))
	if raw == "" {
		return defaultCertCacheTTL
	}
	sec, err := strconv.Atoi(raw)
	if err != nil || sec < 0 {
		return defaultCertCacheTTL
	}
	if sec > 86400 {
		sec = 86400
	}
	return time.Duration(sec) * time.Second
}

func newCertBagCache(cacheDir string, ttl time.Duration) *certBagCache {
	primary := strings.TrimSpace(cacheDir)
	fallback := ""
	if primary != "" {
		fb := defaultCertCacheFallbackDir()
		if filepath.Clean(fb) != filepath.Clean(primary) {
			fallback = fb
		}
	}
	memSalt := make([]byte, 32)
	_, _ = rand.Read(memSalt)
	return &certBagCache{
		cacheDir:    primary,
		fallbackDir: fallback,
		ttl:         ttl,
		nowFn:       time.Now,
		mem:         make(map[string]certBagCacheRecord),
		memSalt:     memSalt,
	}
}

func verifyPrivateCacheDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("cache directory must not be a symlink")
	}
	if !info.IsDir() {
		return errors.New("cache path is not a directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("cache directory permissions too broad: %04o", info.Mode().Perm())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Getuid()) {
			return fmt.Errorf("cache directory owner mismatch: got uid %d", st.Uid)
		}
	}
	return nil
}

func verifyPrivateCacheFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("cache file must not be a symlink")
	}
	if !info.Mode().IsRegular() {
		return errors.New("cache file must be regular")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("cache file permissions too broad: %04o", info.Mode().Perm())
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Getuid()) {
			return fmt.Errorf("cache file owner mismatch: got uid %d", st.Uid)
		}
	}
	return nil
}

func ensurePrivateCacheDir(dir string) error {
	if dir == "" {
		return errors.New("empty cache dir")
	}
	if _, err := os.Lstat(dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return mkErr
		}
		_ = os.Chmod(dir, 0o700)
	}
	return verifyPrivateCacheDir(dir)
}

func loadOrCreateDirSalt(dir string, create bool) ([]byte, error) {
	if err := verifyPrivateCacheDir(dir); err != nil {
		if !create || !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := ensurePrivateCacheDir(dir); err != nil {
			return nil, err
		}
	}
	saltPath := filepath.Join(dir, ".cache-salt")
	if err := verifyPrivateCacheFile(saltPath); err == nil {
		raw, rErr := readCacheRecord(saltPath)
		if rErr == nil && len(raw) == 32 {
			return raw, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !create {
		return nil, os.ErrNotExist
	}
	salt := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(saltPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if err := verifyPrivateCacheFile(saltPath); err != nil {
				return nil, err
			}
			raw, rErr := readCacheRecord(saltPath)
			if rErr == nil && len(raw) == 32 {
				return raw, nil
			}
		}
		return nil, err
	}
	_, wErr := f.Write(salt)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil || sErr != nil || cErr != nil {
		_ = os.Remove(saltPath)
		return nil, errors.New("failed to persist cache salt")
	}
	return salt, nil
}

func validateCachedCertAndInitURL(cert []byte, initURL string) bool {
	if len(cert) == 0 || int64(len(cert)) > maxCertBodyBytes {
		return false
	}
	if _, err := validateAppleNACURL(initURL); err != nil {
		return false
	}
	if err := nacpure.ValidateCertChain(cert); err != nil {
		return false
	}
	return true
}

func (c *certBagCache) readFreshDiskRecord(dir, proxyKey string, now time.Time) (certBagCacheRecord, []byte, bool, bool) {
	if dir == "" {
		return certBagCacheRecord{}, nil, false, true
	}
	if err := verifyPrivateCacheDir(dir); err != nil {
		// Directory missing or unwritable/invalid.
		unusable := !errors.Is(err, os.ErrNotExist)
		if errors.Is(err, os.ErrNotExist) {
			// Check whether parent directory is writable/usable; if not, mark unusable so fallback can serve.
			if mkErr := ensurePrivateCacheDir(dir); mkErr != nil {
				unusable = true
			}
		}
		return certBagCacheRecord{}, nil, false, unusable
	}
	salt, err := loadOrCreateDirSalt(dir, false)
	if err != nil {
		return certBagCacheRecord{}, nil, false, false
	}
	digest := proxyCacheDigestWithSalt(salt, proxyKey)
	path := filepath.Join(dir, digest+".json")
	if err := verifyPrivateCacheFile(path); err != nil {
		return certBagCacheRecord{}, nil, false, false
	}
	raw, err := readCacheRecord(path)
	if err != nil {
		return certBagCacheRecord{}, nil, false, false
	}
	var diskRec certBagCacheRecord
	if err := json.Unmarshal(raw, &diskRec); err != nil {
		return certBagCacheRecord{}, nil, false, false
	}
	if diskRec.CertB64 == "" || diskRec.InitURL == "" || diskRec.FetchedAtUnix <= 0 {
		return certBagCacheRecord{}, nil, false, false
	}
	if int64(len(diskRec.CertB64)) > maxCertBodyBytes*4/3+4 {
		return certBagCacheRecord{}, nil, false, false
	}
	age := now.Sub(time.Unix(diskRec.FetchedAtUnix, 0))
	if age < 0 || age >= c.ttl {
		return certBagCacheRecord{}, nil, false, false
	}
	cert, err := base64.StdEncoding.DecodeString(diskRec.CertB64)
	if err != nil || !validateCachedCertAndInitURL(cert, diskRec.InitURL) {
		return certBagCacheRecord{}, nil, false, false
	}
	return diskRec, cert, true, false
}

func (c *certBagCache) get(proxyKey string) ([]byte, string, bool) {
	if c == nil || c.ttl <= 0 {
		return nil, "", false
	}
	memDigest := proxyCacheDigestWithSalt(c.memSalt, proxyKey)
	now := c.nowFn()

	c.mu.Lock()
	rec, ok := c.mem[memDigest]
	if ok {
		age := now.Sub(time.Unix(rec.FetchedAtUnix, 0))
		if rec.CertB64 == "" || rec.InitURL == "" || rec.FetchedAtUnix <= 0 || age < 0 || age >= c.ttl {
			delete(c.mem, memDigest)
			ok = false
		}
	}
	c.mu.Unlock()

	var cert []byte
	if ok {
		if int64(len(rec.CertB64)) > maxCertBodyBytes*4/3+4 {
			ok = false
		} else {
			decoded, err := base64.StdEncoding.DecodeString(rec.CertB64)
			if err != nil || !validateCachedCertAndInitURL(decoded, rec.InitURL) {
				ok = false
			} else {
				cert = decoded
			}
		}
	}

	if !ok && c.cacheDir != "" {
		diskRec, diskCert, hit, primaryUnusable := c.readFreshDiskRecord(c.cacheDir, proxyKey, now)
		if hit {
			rec = diskRec
			cert = diskCert
			ok = true
		} else if primaryUnusable && c.fallbackDir != "" {
			// Only trust fallbackDir when primary cacheDir is genuinely unavailable/unwritable.
			if fbRec, fbCert, fbHit, _ := c.readFreshDiskRecord(c.fallbackDir, proxyKey, now); fbHit {
				rec = fbRec
				cert = fbCert
				ok = true
			}
		}
	}
	if !ok || len(cert) == 0 {
		return nil, "", false
	}
	c.mu.Lock()
	c.rememberLocked(memDigest, rec)
	c.mu.Unlock()
	return cert, rec.InitURL, true
}

func (c *certBagCache) writeDiskRecordLocked(dir, proxyKey string, raw []byte) (written bool, dirUnwritable bool) {
	if dir == "" {
		return false, false
	}
	if err := ensurePrivateCacheDir(dir); err != nil {
		return false, true
	}
	salt, err := loadOrCreateDirSalt(dir, true)
	if err != nil {
		return false, true
	}
	digest := proxyCacheDigestWithSalt(salt, proxyKey)
	tmpFile, err := os.CreateTemp(dir, digest+".*.tmp")
	if err != nil {
		return false, true
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	_ = tmpFile.Chmod(0o600)
	_, wErr := tmpFile.Write(raw)
	sErr := tmpFile.Sync()
	cErr := tmpFile.Close()
	if wErr != nil || sErr != nil || cErr != nil {
		return false, false
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, digest+".json")); err != nil {
		return false, false
	}
	c.pruneDiskDirLocked(dir)
	return true, false
}

func (c *certBagCache) put(proxyKey string, cert []byte, initURL string) {
	if c == nil || c.ttl <= 0 || !validateCachedCertAndInitURL(cert, initURL) {
		return
	}
	memDigest := proxyCacheDigestWithSalt(c.memSalt, proxyKey)
	rec := certBagCacheRecord{
		CertB64:       base64.StdEncoding.EncodeToString(cert),
		InitURL:       strings.TrimSpace(initURL),
		FetchedAtUnix: c.nowFn().Unix(),
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rememberLocked(memDigest, rec)

	if c.cacheDir == "" {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil || int64(len(raw)) > maxCacheRecordBytes {
		return
	}
	if _, unwritable := c.writeDiskRecordLocked(c.cacheDir, proxyKey, raw); unwritable && c.fallbackDir != "" {
		_, _ = c.writeDiskRecordLocked(c.fallbackDir, proxyKey, raw)
	}
}

func readCacheRecord(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("cache record is not a regular file")
	}
	return readBounded(f, maxCacheRecordBytes)
}

func (c *certBagCache) rememberLocked(key string, rec certBagCacheRecord) {
	for k, old := range c.mem {
		age := c.nowFn().Sub(time.Unix(old.FetchedAtUnix, 0))
		if age < 0 || age >= c.ttl {
			delete(c.mem, k)
		}
	}
	c.mem[key] = rec
	for len(c.mem) > maxCertCacheEntries {
		victim := ""
		var oldest int64
		for k, old := range c.mem {
			if k != key && (victim == "" || old.FetchedAtUnix < oldest) {
				victim, oldest = k, old.FetchedAtUnix
			}
		}
		delete(c.mem, victim)
	}
}

func (c *certBagCache) pruneDiskDirLocked(dir string) {
	if err := verifyPrivateCacheDir(dir); err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type diskEntry struct {
		name  string
		mtime time.Time
	}
	var records []diskEntry
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || len(name) != 69 || !strings.HasSuffix(name, ".json") {
			continue
		}
		if _, err := hex.DecodeString(strings.TrimSuffix(name, ".json")); err != nil {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if info, err := entry.Info(); err == nil {
			records = append(records, diskEntry{name, info.ModTime()})
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].mtime.Before(records[j].mtime) })
	for len(records) > maxCertCacheEntries {
		_ = os.Remove(filepath.Join(dir, records[0].name))
		records = records[1:]
	}
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("response exceeds byte limit")
	}
	return body, nil
}

func readResponseBody(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return readBounded(resp.Body, limit)
}

func fetchValidationCertWithCache(
	ctx context.Context,
	client *http.Client,
	proxyKey string,
	userAgent string,
	cache *certBagCache,
	certEndpoint string,
	bagEndpoint string,
	fallbackInitURL string,
) ([]byte, string, error) {
	ua := resolveNACUserAgent(userAgent, "", "")
	normProxyKey := normalizeProxyCacheKey(proxyKey)
	cacheParts, _ := json.Marshal([]string{normProxyKey, ua, certEndpoint, bagEndpoint, fallbackInitURL})
	cacheKey := string(cacheParts)
	if cache != nil {
		if cachedCert, cachedInit, ok := cache.get(cacheKey); ok {
			return cachedCert, cachedInit, nil
		}
	}

	certURL := certEndpoint
	initURL := fallbackInitURL
	if _, err := validateAppleNACURL(certURL); err != nil {
		return nil, "", fmt.Errorf("invalid cert url: %w", err)
	}
	if _, err := validateAppleNACURL(bagEndpoint); err != nil {
		return nil, "", fmt.Errorf("invalid bag url: %w", err)
	}
	if _, err := validateAppleNACURL(initURL); err != nil {
		return nil, "", fmt.Errorf("invalid init url: %w", err)
	}

	if cert, err := getPlistBytesField(ctx, client, certURL, "cert", ua); err == nil && len(cert) > 0 {
		if cache != nil {
			cache.put(cacheKey, cert, initURL)
		}
		return cert, initURL, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bagEndpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	body, rErr := readResponseBody(resp, maxBagBodyBytes)
	if rErr != nil {
		return nil, "", fmt.Errorf("ids bag: %w", rErr)
	}
	var bagDoc map[string]any
	if _, err := plist.Unmarshal(body, &bagDoc); err == nil {
		if bagMap, ok := bagDoc["bag"].([]byte); ok && len(bagMap) > 0 {
			var inner map[string]any
			if _, err := plist.Unmarshal(bagMap, &inner); err == nil {
				bagDoc = inner
			}
		}
		if u, ok := bagDoc["id-validation-cert"].(string); ok && strings.TrimSpace(u) != "" {
			parsed, vErr := validateAppleNACURL(u)
			if vErr != nil {
				return nil, "", fmt.Errorf("invalid bag cert url: %w", vErr)
			}
			certURL = parsed.String()
		}
		if u, ok := bagDoc["id-initialize-validation"].(string); ok && strings.TrimSpace(u) != "" {
			parsed, vErr := validateAppleNACURL(u)
			if vErr != nil {
				return nil, "", fmt.Errorf("invalid bag init url: %w", vErr)
			}
			initURL = parsed.String()
		}
	}
	cert, err := getPlistBytesField(ctx, client, certURL, "cert", ua)
	if err != nil || len(cert) == 0 {
		return nil, "", fmt.Errorf("validation cert unavailable: %w", err)
	}
	if cache != nil {
		cache.put(cacheKey, cert, initURL)
	}
	return cert, initURL, nil
}

func getPlistBytesField(ctx context.Context, client *http.Client, endpoint, field, userAgent string) ([]byte, error) {
	if _, err := validateAppleNACURL(endpoint); err != nil {
		return nil, fmt.Errorf("invalid endpoint url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", resolveNACUserAgent(userAgent, "", ""))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	body, rErr := readResponseBody(resp, maxCertBodyBytes)
	if rErr != nil {
		return nil, rErr
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	raw, ok := doc[field].([]byte)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("missing %s field", field)
	}
	return raw, nil
}

func fetchSessionInfo(ctx context.Context, client *http.Client, endpoint string, sessionReq []byte, userAgent string) ([]byte, error) {
	if _, err := validateAppleNACURL(endpoint); err != nil {
		return nil, fmt.Errorf("invalid session endpoint url: %w", err)
	}
	payload, err := plist.Marshal(map[string]any{
		"session-info-request": sessionReq,
	}, plist.XMLFormat)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", resolveNACUserAgent(userAgent, "", ""))
	req.Header.Set("Content-Type", "application/x-apple-plist")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	body, rErr := readResponseBody(resp, maxCertBodyBytes)
	if rErr != nil {
		return nil, rErr
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	raw, ok := doc["session-info"].([]byte)
	if !ok || len(raw) == 0 {
		return nil, errors.New("missing session-info in response")
	}
	return raw, nil
}

func parseUUID16(raw string) ([16]byte, string, error) {
	var out [16]byte
	clean := strings.ReplaceAll(strings.TrimSpace(raw), "-", "")
	if len(clean) != 32 {
		return out, "", errors.New("invalid uuid length")
	}
	decoded, err := hex.DecodeString(clean)
	if err != nil || len(decoded) != 16 {
		return out, "", errors.New("invalid uuid hex")
	}
	copy(out[:], decoded)
	formatted := strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", out[0:4], out[4:6], out[6:8], out[8:10], out[10:16]))
	return out, formatted, nil
}

func uuidV5(ns [16]byte, name string) ([16]byte, string) {
	h := sha1.New()
	_, _ = h.Write(ns[:])
	_, _ = h.Write([]byte(name))
	sum := h.Sum(nil)
	var out [16]byte
	copy(out[:], sum[:16])
	out[6] = (out[6] & 0x0f) | 0x50
	out[8] = (out[8] & 0x3f) | 0x80
	formatted := strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", out[0:4], out[4:6], out[6:8], out[8:10], out[10:16]))
	return out, formatted
}

func parseEncHexBytes(raw string) ([]byte, bool) {
	clean := strings.TrimSpace(strings.ReplaceAll(raw, " ", ""))
	if len(clean) < 2 || len(clean) > 510 || len(clean)%2 != 0 {
		return nil, false
	}
	b, err := hex.DecodeString(clean)
	if err != nil || len(b) == 0 || len(b) > 0xff {
		return nil, false
	}
	return b, true
}

func parseAllEncryptedFields(in *nacHardwareJSON) (serialEnc, platEnc, rootEnc, romEnc, mlbEnc []byte, ok bool) {
	if in == nil {
		return nil, nil, nil, nil, nil, false
	}
	var ok1, ok2, ok3, ok4, ok5 bool
	serialEnc, ok1 = parseEncHexBytes(in.SerialEncHex)
	platEnc, ok2 = parseEncHexBytes(in.PlatformUUIDEncHex)
	rootEnc, ok3 = parseEncHexBytes(in.RootDiskUUIDEncHex)
	romEnc, ok4 = parseEncHexBytes(in.ROMEncHex)
	mlbEnc, ok5 = parseEncHexBytes(in.MLBEncHex)
	ok = ok1 && ok2 && ok3 && ok4 && ok5
	return
}

func readBoundedTrimmedFile(path string, maxBytes int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := readBounded(f, maxBytes)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func resolveOABSCode(reqCode string) (string, error) {
	if c := strings.TrimSpace(reqCode); c != "" {
		return c, nil
	}
	if path := strings.TrimSpace(os.Getenv("SIDECAR_NAC_OABS_CODE_FILE")); path != "" {
		loaded, err := readBoundedTrimmedFile(path, 4096)
		if err != nil {
			return "", &nacReasonError{Code: "nac_oabs_code_required"}
		}
		return loaded, nil
	}
	return strings.TrimSpace(os.Getenv("SIDECAR_NAC_OABS_CODE")), nil
}

func resolveOABSInput(req *nacRequest) (text string, code string, configured bool, fromGlobalEnv bool, err error) {
	if req != nil {
		text = strings.TrimSpace(req.OABSExport)
	}
	if text == "" {
		if path := strings.TrimSpace(os.Getenv("SIDECAR_NAC_OABS_FILE")); path != "" {
			loaded, rErr := readBoundedTrimmedFile(path, 2<<20)
			if rErr != nil || loaded == "" {
				return "", "", true, true, &nacReasonError{Code: "nac_oabs_invalid"}
			}
			text = loaded
			fromGlobalEnv = true
		} else {
			text = strings.TrimSpace(os.Getenv("SIDECAR_NAC_OABS_EXPORT"))
			if text != "" {
				fromGlobalEnv = true
			}
		}
	}
	if text == "" {
		return "", "", false, false, nil
	}
	reqCode := ""
	if req != nil {
		reqCode = req.OABSCode
	}
	code, err = resolveOABSCode(reqCode)
	if err != nil {
		return "", "", true, fromGlobalEnv, err
	}
	return text, code, true, fromGlobalEnv, nil
}

func classifyOABSError(err error, codeProvided bool) error {
	if err == nil {
		return nil
	}
	var reasonErr *nacReasonError
	if errors.As(err, &reasonErr) {
		return reasonErr
	}
	var pureErr *nacpure.Error
	if errors.As(err, &pureErr) {
		if pureErr.Code == "nac_oabs_code_required" {
			return &nacReasonError{Code: "nac_oabs_code_required"}
		}
		return &nacReasonError{Code: "nac_oabs_invalid"}
	}
	lower := strings.ToLower(err.Error())
	if !codeProvided && (strings.Contains(lower, "code_required") || strings.Contains(lower, "activation code")) {
		return &nacReasonError{Code: "nac_oabs_code_required"}
	}
	return &nacReasonError{Code: "nac_oabs_invalid"}
}

func parseOABSHardware(oabsText, oabsCode string) (resolvedHardware, string, string, bool, error) {
	exp, err := nacpure.ParseOABS(oabsText, oabsCode)
	if err != nil {
		return resolvedHardware{}, "", "", false, classifyOABSError(err, strings.TrimSpace(oabsCode) != "")
	}
	if exp == nil {
		return resolvedHardware{}, "", "", false, &nacReasonError{Code: "nac_oabs_invalid"}
	}
	hw, err := resolvedHardwareFromPure(&exp.Hardware)
	if err != nil {
		return resolvedHardware{}, "", "", false, err
	}
	return hw, strings.TrimSpace(exp.ICloudHelperUA), strings.TrimSpace(exp.MacOSProductVersion), exp.PreventSharing, nil
}

func resolveHardwarePool(req *nacRequest) []nacHardwareJSON {
	if req != nil && len(req.HardwarePool) > 0 {
		return req.HardwarePool
	}
	var rawPool string
	if path := strings.TrimSpace(os.Getenv("SIDECAR_NAC_HARDWARE_FILE")); path != "" {
		if loaded, err := readBoundedTrimmedFile(path, 4<<20); err == nil {
			rawPool = loaded
		}
	}
	if rawPool == "" {
		rawPool = strings.TrimSpace(os.Getenv("SIDECAR_NAC_HARDWARE_JSON"))
	}
	if rawPool == "" {
		return nil
	}
	var list []nacHardwareJSON
	if strings.HasPrefix(rawPool, "[") {
		_ = json.Unmarshal([]byte(rawPool), &list)
	} else {
		var single nacHardwareJSON
		if err := json.Unmarshal([]byte(rawPool), &single); err == nil {
			list = []nacHardwareJSON{single}
		}
	}
	return list
}

const maxXNULibBytes = int64(32 << 20)

func validateSharedLibraryFile(libPath, expectedSHA256 string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(libPath))
	if clean == "" || clean == "." {
		return "", errors.New("empty shared library path")
	}
	st, err := os.Lstat(clean)
	if err != nil {
		return "", err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("shared library must not be a symlink")
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("shared library must be a regular file")
	}
	if st.Mode().Perm()&0o022 != 0 {
		return "", errors.New("shared library must not be group/world writable")
	}
	if st.Size() <= 0 || st.Size() > maxXNULibBytes {
		return "", errors.New("shared library size out of range")
	}
	expected := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if expected != "" {
		if len(expected) != 64 {
			return "", errors.New("invalid expected sha256 length")
		}
		if _, err := hex.DecodeString(expected); err != nil {
			return "", errors.New("invalid expected sha256 hex")
		}
		f, err := os.Open(clean)
		if err != nil {
			return "", err
		}
		defer f.Close()
		finfo, err := f.Stat()
		if err != nil || !finfo.Mode().IsRegular() || finfo.Size() > maxXNULibBytes {
			return "", errors.New("shared library changed during hash check")
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(f, maxXNULibBytes+1))
		if err != nil || n > maxXNULibBytes {
			return "", errors.New("failed hashing shared library")
		}
		if hex.EncodeToString(h.Sum(nil)) != expected {
			return "", errors.New("shared library sha256 mismatch")
		}
	}
	return clean, nil
}

func loadXNUEncryptor(libPath string) (func([]byte) ([17]byte, error), func(), bool) {
	cleanPath, err := validateSharedLibraryFile(libPath, os.Getenv("SIDECAR_NAC_XNU_LIB_SHA256"))
	if err != nil {
		return nil, nil, false
	}
	handle, err := purego.Dlopen(cleanPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil || handle == 0 {
		return nil, nil, false
	}
	var closeOnce sync.Once
	closeLibrary := func() { closeOnce.Do(func() { _ = purego.Dlclose(handle) }) }
	symbol, err := purego.Dlsym(handle, "xnu_io_encrypt")
	if err != nil {
		closeLibrary()
		return nil, nil, false
	}
	var cEncrypt func(inPtr uintptr, inLen uintptr, outPtr uintptr) int32
	purego.RegisterFunc(&cEncrypt, symbol)
	return func(in []byte) ([17]byte, error) {
		var out [17]byte
		if len(in) == 0 {
			return out, errors.New("empty xnu input")
		}
		var pinner runtime.Pinner
		pinner.Pin(&in[0])
		pinner.Pin(&out[0])
		defer pinner.Unpin()
		rc := cEncrypt(uintptr(unsafe.Pointer(&in[0])), uintptr(len(in)), uintptr(unsafe.Pointer(&out[0])))
		if rc != 0 {
			return out, fmt.Errorf("xnu_io_encrypt rc=%d", rc)
		}
		return out, nil
	}, closeLibrary, true
}

func deriveDeterministicSerial(seed string) string {
	const alphabet = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	sum := sha256.Sum256([]byte("nac-serial:" + seed))
	var b strings.Builder
	b.WriteString("C02")
	for i := 0; i < 9; i++ {
		b.WriteByte(alphabet[int(sum[i])%len(alphabet)])
	}
	return b.String()
}

func deriveOpenCoreMLB(productName, serial string) string {
	const (
		base34    = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
		weekChars = "123456789CDFGHJKLMNPQRSTVW"
		mlbAlpha  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		mlbRev    = "ABCDEFGHJKLMNPQRSTUVWXYZ123456789"
	)
	cleanModel := strings.ToUpper(strings.TrimSpace(productName))
	cleanSerial := strings.ToUpper(strings.TrimSpace(serial))
	mlbPrefix := "C02"
	eeeCodes := []string{"J1GH", "J1GJ", "KGYG", "L40G"}
	switch {
	case strings.EqualFold(cleanModel, "MacBookPro16,1"):
		mlbPrefix = "C02"
		eeeCodes = []string{"N72F", "N72G", "MD6H", "MD6J"}
	case strings.EqualFold(cleanModel, "MacBookAir8,1"):
		mlbPrefix = "FV9"
		eeeCodes = []string{"KN2R", "KN2P", "KN2Q", "KN2T"}
	case strings.EqualFold(cleanModel, "Macmini8,1"):
		mlbPrefix = "C07"
		eeeCodes = []string{"K41F", "K41G", "K41H", "K41J"}
	case strings.EqualFold(cleanModel, "MacBookPro15,2"):
		mlbPrefix = "C02"
		eeeCodes = []string{"LVCG", "LVCH", "J1GQ", "J1GR"}
	case strings.EqualFold(cleanModel, "MacBookPro15,4"):
		mlbPrefix = "FV9"
		eeeCodes = []string{"N3H7", "N3H8", "N3H9", "N3HC"}
	case strings.EqualFold(cleanModel, "MacBookPro16,2"):
		mlbPrefix = "C02"
		eeeCodes = []string{"P43K", "P43L", "P43M", "P43N"}
	case strings.EqualFold(cleanModel, "MacBookPro16,3"):
		mlbPrefix = "C02"
		eeeCodes = []string{"P29F", "P29G", "P29H", "P29J"}
	case strings.EqualFold(cleanModel, "MacBookAir8,2"):
		mlbPrefix = "FV9"
		eeeCodes = []string{"MD7F", "MD7G", "MD7H", "MD7J"}
	case strings.EqualFold(cleanModel, "MacBookAir9,1"):
		mlbPrefix = "C02"
		eeeCodes = []string{"P3Q6", "P3Q7", "P3Q8", "P3Q9"}
	case strings.EqualFold(cleanModel, "iMac19,1"):
		mlbPrefix = "C02"
		eeeCodes = []string{"L9X6", "L9X7", "L9X8", "L9X9"}
	case strings.EqualFold(cleanModel, "iMac20,1"):
		mlbPrefix = "C02"
		eeeCodes = []string{"Q11F", "Q11G", "Q11H", "Q11J"}
	case strings.HasPrefix(cleanSerial, "FVF"), strings.HasPrefix(cleanSerial, "FV9"):
		mlbPrefix = "FV9"
		eeeCodes = []string{"KN2R", "KN2P", "KN2Q", "KN2T"}
	case strings.HasPrefix(cleanSerial, "C07"):
		mlbPrefix = "C07"
		eeeCodes = []string{"K41F", "K41G", "K41H", "K41J"}
	}
	sum := sha256.Sum256([]byte("opencore-mlb-v1:" + cleanModel + ":" + cleanSerial))
	yearDigit := byte('9')
	halfOffset := 0
	if len(cleanSerial) >= 4 {
		switch cleanSerial[3] {
		case 'W':
			yearDigit, halfOffset = '8', 0
		case 'X':
			yearDigit, halfOffset = '8', 26
		case 'Y':
			yearDigit, halfOffset = '9', 0
		case 'Z':
			yearDigit, halfOffset = '9', 26
		case 'C':
			yearDigit, halfOffset = '0', 0
		case 'D':
			yearDigit, halfOffset = '0', 26
		case 'F':
			yearDigit, halfOffset = '1', 0
		case 'G':
			yearDigit, halfOffset = '1', 26
		}
	}
	weekNum := int(sum[6]%52) + 1
	if len(cleanSerial) >= 5 {
		if wIdx := strings.IndexByte(weekChars, cleanSerial[4]); wIdx >= 0 {
			weekNum = halfOffset + wIdx + 1
		}
	}
	weekStr := fmt.Sprintf("%02d", weekNum)
	eee := eeeCodes[int(sum[4])%len(eeeCodes)]

	var mlb [17]byte
	copy(mlb[0:3], mlbPrefix)
	mlb[3] = yearDigit
	copy(mlb[4:6], weekStr)
	mlb[6] = byte('1' + (sum[0] % 7))
	mlb[7] = '0'
	mlb[8] = byte('0' + (sum[1] % 10))
	mlb[9] = mlbAlpha[int(sum[2])%len(mlbAlpha)]
	mlb[10] = mlbAlpha[int(sum[3])%len(mlbAlpha)]
	copy(mlb[11:15], eee)
	mlb[15] = mlbRev[int(sum[5])%len(mlbRev)]

	total := 0
	for i := 0; i < 16; i++ {
		idx := strings.IndexByte(base34, mlb[i])
		if idx < 0 {
			idx = 0
		}
		weight := 1
		if i%2 == 1 {
			weight = 3
		}
		total += idx * weight
	}
	checkIdx := (34 - (total % 34)) % 34
	mlb[16] = base34[checkIdx]
	return string(mlb[:])
}

func isAppleSiliconProductName(model string) bool {
	m := strings.TrimSpace(model)
	if m == "" {
		return false
	}
	lower := strings.ToLower(m)
	for _, prefix := range []string{
		"mac13,", "mac14,", "mac15,", "mac16,", "mac17,",
		"macbookair10,", "macbookpro17,", "macbookpro18,",
		"macmini9,", "imac21,",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func hasCompleteIntelHardware(in *nacHardwareJSON) bool {
	if in == nil {
		return false
	}
	serial := strings.TrimSpace(in.SerialNumber)
	mlb := strings.TrimSpace(in.MLB)
	if len(serial) < 10 || len(serial) > 14 || len(mlb) != 17 {
		return false
	}
	if isAppleSiliconProductName(in.ProductName) {
		return false
	}
	return true
}

var appleMACOUIs = [][3]byte{
	{0x38, 0xf9, 0xd3},
	{0xac, 0xbc, 0x32},
	{0xa4, 0x83, 0xe7},
	{0xf0, 0x18, 0x98},
	{0xdc, 0xa9, 0x04},
	{0x8c, 0x85, 0x90},
	{0x3c, 0x22, 0xfb},
	{0xf4, 0x5c, 0x89},
	{0x78, 0x4f, 0x43},
	{0xbc, 0xd0, 0x74},
}

func deriveDeterministicROM(deviceID, serial string, mac [6]byte) [6]byte {
	cleanDev := strings.ToUpper(strings.TrimSpace(deviceID))
	cleanSerial := strings.ToUpper(strings.TrimSpace(serial))
	macHex := strings.ToLower(hex.EncodeToString(mac[:]))
	sum := sha256.Sum256([]byte("intel-rom-v1:" + cleanDev + ":" + cleanSerial + ":" + macHex))
	var rom [6]byte
	copy(rom[:], sum[:6])
	if rom == mac {
		rom[5] ^= 0xff
	}
	return rom
}

func allowSharedHardwareFallback() bool {
	return strings.TrimSpace(os.Getenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK")) == "1"
}

func buildIntelHardwareBase(seed string, chosen *nacHardwareJSON) (resolvedHardware, [16]byte, [16]byte) {
	var hw resolvedHardware
	hw.ProductName = "MacBookAir8,1"
	hw.BoardID = "Mac-827FAC58A8FDFA22"
	hw.OSBuild = "22F8"
	if v := strings.TrimSpace(chosen.ProductName); v != "" {
		hw.ProductName = v
	}
	if v := strings.TrimSpace(chosen.BoardID); v != "" {
		hw.BoardID = v
	}
	if v := strings.TrimSpace(chosen.OSBuild); v != "" {
		hw.OSBuild = v
	}
	hw.Serial = strings.ToUpper(strings.TrimSpace(chosen.SerialNumber))
	rawDevID := strings.TrimSpace(chosen.DeviceID)
	idVer := chosen.IdentityVersion
	rawMAC := strings.TrimSpace(chosen.MACAddressHex)
	rawROM := strings.TrimSpace(chosen.ROMHex)
	rawMLB := strings.ToUpper(strings.TrimSpace(chosen.MLB))

	if hw.Serial == "" {
		hw.Serial = deriveDeterministicSerial(seed)
	}

	var devBytes [16]byte
	var devStr string
	if parsedBytes, parsedStr, err := parseUUID16(rawDevID); err == nil {
		devBytes = parsedBytes
		devStr = parsedStr
	} else {
		var ns [16]byte
		sum := sha256.Sum256([]byte("nac-dev-ns:" + seed))
		copy(ns[:], sum[:16])
		devBytes, devStr = uuidV5(ns, hw.Serial)
	}

	var platBytes, rootBytes [16]byte
	if parsedBytes, parsedStr, err := parseUUID16(chosen.PlatformUUID); err == nil {
		platBytes = parsedBytes
		hw.PlatformUUID = parsedStr
	} else if idVer >= 2 {
		platBytes, hw.PlatformUUID = uuidV5(devBytes, "icloud-mail-platform-v2")
	} else {
		platBytes = devBytes
		hw.PlatformUUID = devStr
	}

	if parsedBytes, parsedStr, err := parseUUID16(chosen.RootDiskUUID); err == nil {
		rootBytes = parsedBytes
		hw.RootDiskUUID = parsedStr
	} else if idVer >= 2 {
		rootBytes, hw.RootDiskUUID = uuidV5(devBytes, "icloud-mail-root-v2")
	} else {
		rootBytes = devBytes
		hw.RootDiskUUID = devStr
	}

	if b, err := hex.DecodeString(strings.ReplaceAll(rawMAC, ":", "")); err == nil && len(b) == 6 {
		copy(hw.MAC[:], b)
	} else if idVer >= 3 {
		macHash := sha256.Sum256([]byte("nac-mac-v3:" + seed + ":" + hw.Serial))
		oui := appleMACOUIs[int(macHash[0])%len(appleMACOUIs)]
		copy(hw.MAC[0:3], oui[:])
		hw.MAC[0] &= 0xfc
		copy(hw.MAC[3:6], macHash[1:4])
	} else {
		macHash := sha256.Sum256([]byte("nac-mac:" + seed + ":" + hw.Serial))
		copy(hw.MAC[:], macHash[:6])
		hw.MAC[0] = (hw.MAC[0] & 0xfe) | 0x02
	}

	if b, err := hex.DecodeString(strings.ReplaceAll(rawROM, ":", "")); err == nil && len(b) > 0 && len(b) <= 0xff {
		hw.ROM = b
	} else if idVer >= 3 {
		rom6 := deriveDeterministicROM(devStr, hw.Serial, hw.MAC)
		hw.ROM = append([]byte(nil), rom6[:]...)
	} else {
		hw.ROM = append([]byte(nil), hw.MAC[:]...)
	}

	if len(rawMLB) == 17 {
		hw.MLB = rawMLB
	} else {
		hw.MLB = deriveOpenCoreMLB(hw.ProductName, hw.Serial)
	}
	return hw, platBytes, rootBytes
}

func encryptIntelHardwareWithXNU(hw resolvedHardware, platBytes, rootBytes [16]byte, encFn func([]byte) ([17]byte, error)) (resolvedHardware, error) {
	if encFn == nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_hardware_enc_unavailable"}
	}
	enc, err := encFn([]byte(hw.Serial))
	if err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_xnu_encrypt_failed"}
	}
	hw.SerialEnc = append([]byte(nil), enc[:]...)

	if enc, err = encFn(platBytes[:]); err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_xnu_encrypt_failed"}
	}
	hw.PlatformUUIDEnc = append([]byte(nil), enc[:]...)

	if enc, err = encFn(rootBytes[:]); err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_xnu_encrypt_failed"}
	}
	hw.RootDiskUUIDEnc = append([]byte(nil), enc[:]...)

	if enc, err = encFn(hw.ROM); err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_xnu_encrypt_failed"}
	}
	hw.ROMEnc = append([]byte(nil), enc[:]...)

	if enc, err = encFn([]byte(hw.MLB)); err != nil {
		return resolvedHardware{}, &nacReasonError{Code: "nac_xnu_encrypt_failed"}
	}
	hw.MLBEnc = append([]byte(nil), enc[:]...)
	return hw, nil
}

func resolveHardwareForRequest(req *nacRequest, loadEnc func() (func([]byte) ([17]byte, error), bool)) (resolvedHardwareResult, error) {
	seed := "default-account"
	if req != nil {
		if s := strings.TrimSpace(req.AccountKey); s != "" {
			seed = s
		}
	}

	var encLoaded bool
	var encFn func([]byte) ([17]byte, error)
	var encOK bool
	getEnc := func() (func([]byte) ([17]byte, error), bool) {
		if !encLoaded {
			encLoaded = true
			if loadEnc != nil {
				encFn, encOK = loadEnc()
			}
		}
		return encFn, encOK && encFn != nil
	}

	// Priority 1 & 2: Complete per-account Intel hardware with either embedded 5 *_enc_hex
	// or a live local libxnu_io_enc.so encryptor. If neither is available, do NOT block
	// explicit OABS configured in Priority 3.
	if req != nil && hasCompleteIntelHardware(req.Hardware) {
		if sEnc, pEnc, rEnc, romEnc, mEnc, ok := parseAllEncryptedFields(req.Hardware); ok {
			hw, _, _ := buildIntelHardwareBase(seed, req.Hardware)
			hw.SerialEnc = sEnc
			hw.PlatformUUIDEnc = pEnc
			hw.RootDiskUUIDEnc = rEnc
			hw.ROMEnc = romEnc
			hw.MLBEnc = mEnc
			return resolvedHardwareResult{
				Hardware: hw,
				Source:   "account_xnu",
			}, nil
		}
		if fn, ok := getEnc(); ok {
			hw, platBytes, rootBytes := buildIntelHardwareBase(seed, req.Hardware)
			hw, err := encryptIntelHardwareWithXNU(hw, platBytes, rootBytes, fn)
			if err != nil {
				return resolvedHardwareResult{}, err
			}
			return resolvedHardwareResult{
				Hardware: hw,
				Source:   "account_xnu",
			}, nil
		}
	}

	// Priority 3: Explicit real-Mac OABS export (stdin > file > env).
	oabsText, oabsCode, hasOABS, fromGlobalEnv, oabsErr := resolveOABSInput(req)
	if oabsErr != nil {
		return resolvedHardwareResult{}, oabsErr
	}
	if hasOABS {
		hw, ua, osVer, preventSharing, err := parseOABSHardware(oabsText, oabsCode)
		if err != nil {
			return resolvedHardwareResult{}, err
		}
		if preventSharing {
			reqAccount := ""
			if req != nil {
				reqAccount = strings.TrimSpace(req.AccountKey)
			}
			if owner := strings.TrimSpace(os.Getenv("SIDECAR_NAC_OABS_OWNER_ACCOUNT_KEY")); owner != "" && reqAccount != owner {
				return resolvedHardwareResult{}, &nacReasonError{Code: "nac_oabs_shared_disabled"}
			}
			if fromGlobalEnv && (reqAccount == "" || allowSharedHardwareFallback()) {
				return resolvedHardwareResult{}, &nacReasonError{Code: "nac_oabs_shared_disabled"}
			}
			// Reject plain (unencrypted) OABS with PreventSharing=true when no explicit account owner is specified.
			if strings.TrimSpace(oabsCode) == "" && reqAccount == "" {
				return resolvedHardwareResult{}, &nacReasonError{Code: "nac_oabs_shared_disabled"}
			}
		}
		return resolvedHardwareResult{
			Hardware:      hw,
			Source:        "oabs_export",
			OABSUserAgent: ua,
			OABSOSVersion: osVer,
		}, nil
	}

	// Priority 4: Shared hardware pool (ONLY when NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1).
	if allowSharedHardwareFallback() {
		pool := resolveHardwarePool(req)
		if len(pool) > 0 {
			type poolCandidate struct {
				fromOABS bool
				oabsRes  resolvedHardwareResult
				item     nacHardwareJSON
				hasEnc   bool
				sEnc     []byte
				pEnc     []byte
				rEnc     []byte
				romEnc   []byte
				mEnc     []byte
			}
			var fallbackCode string
			if req != nil {
				fallbackCode, _ = resolveOABSCode(req.OABSCode)
			} else {
				fallbackCode, _ = resolveOABSCode("")
			}
			var candidates []poolCandidate
			blockedByPreventSharing := false
			for _, rawItem := range pool {
				item := rawItem
				if strings.TrimSpace(item.OABSExport) != "" {
					code := strings.TrimSpace(item.OABSCode)
					if code == "" {
						code = fallbackCode
					}
					if hw, ua, osVer, preventSharing, err := parseOABSHardware(item.OABSExport, code); err == nil {
						if preventSharing {
							// Enforce PreventSharing strictly: never allow flag=1 OABS into shared pools.
							blockedByPreventSharing = true
							continue
						}
						candidates = append(candidates, poolCandidate{
							fromOABS: true,
							oabsRes: resolvedHardwareResult{
								Hardware:      hw,
								Source:        "shared_pool",
								OABSUserAgent: ua,
								OABSOSVersion: osVer,
							},
						})
					}
					continue
				}
				if !hasCompleteIntelHardware(&item) {
					continue
				}
				if sEnc, pEnc, rEnc, romEnc, mEnc, ok := parseAllEncryptedFields(&item); ok {
					candidates = append(candidates, poolCandidate{
						item:   item,
						hasEnc: true,
						sEnc:   sEnc,
						pEnc:   pEnc,
						rEnc:   rEnc,
						romEnc: romEnc,
						mEnc:   mEnc,
					})
					continue
				}
				if _, ok := getEnc(); ok {
					candidates = append(candidates, poolCandidate{
						item: item,
					})
				}
			}
			if len(candidates) > 0 {
				sum := sha256.Sum256([]byte("nac-pool:" + seed))
				idx := int(binary.BigEndian.Uint32(sum[:4]) % uint32(len(candidates)))
				picked := candidates[idx]
				if picked.fromOABS {
					return picked.oabsRes, nil
				}
				hw, platBytes, rootBytes := buildIntelHardwareBase(seed, &picked.item)
				if picked.hasEnc {
					hw.SerialEnc = picked.sEnc
					hw.PlatformUUIDEnc = picked.pEnc
					hw.RootDiskUUIDEnc = picked.rEnc
					hw.ROMEnc = picked.romEnc
					hw.MLBEnc = picked.mEnc
					return resolvedHardwareResult{
						Hardware: hw,
						Source:   "shared_pool",
					}, nil
				}
				fn, _ := getEnc()
				hw, err := encryptIntelHardwareWithXNU(hw, platBytes, rootBytes, fn)
				if err != nil {
					return resolvedHardwareResult{}, err
				}
				return resolvedHardwareResult{
					Hardware: hw,
					Source:   "shared_pool",
				}, nil
			}
			if blockedByPreventSharing {
				return resolvedHardwareResult{}, &nacReasonError{Code: "nac_oabs_shared_disabled"}
			}
		}
	}

	// Priority 5: Strict fail-closed (no hardcoded real-Mac baseline fallback).
	return resolvedHardwareResult{}, &nacReasonError{Code: "nac_hardware_enc_unavailable"}
}

func buildHardwareWithEncryptor(accountKey string, in *nacHardwareJSON, loadEnc func() (func([]byte) ([17]byte, error), bool)) (resolvedHardware, error) {
	res, err := resolveHardwareForRequest(&nacRequest{
		AccountKey: accountKey,
		Hardware:   in,
	}, loadEnc)
	if err != nil {
		return resolvedHardware{}, err
	}
	return res.Hardware, nil
}

type cfObjectKind int

const (
	cfKindData cfObjectKind = 1
	cfKindStr  cfObjectKind = 2
	cfKindDict cfObjectKind = 3
)

type cfObject struct {
	kind     cfObjectKind
	strVal   string
	dataVal  []byte
	dataAddr uint64
	dictVal  map[string]uint64
}

type nacAllocation struct {
	size     uint64
	reserved uint64
}

type nacMachine struct {
	engine         *unicorn.Engine
	hook           *unicorn.Hook
	hw             resolvedHardware
	entries        map[uint64]nacShimEntry
	symbols        map[string]uint64
	codeCursor     uint64
	dataCursor     uint64
	heapCursor     uint64
	allocations    map[uint64]nacAllocation
	errnoAddr      uint64
	cfNextID       uint64
	cfObjects      map[uint64]*cfObject
	ethIterPending bool
	fault          error
}

type nacShimEntry struct {
	name    string
	handler func() error
}

func alignUp(v, a uint64) uint64 {
	return (v + a - 1) &^ (a - 1)
}

func openNACMachine(ctx context.Context, rawBinary []byte, hw resolvedHardware) (*nacMachine, error) {
	img, err := machimage.Open("IMDAppleServices", rawBinary)
	if err != nil {
		return nil, err
	}
	engine, err := unicorn.New(ctx)
	if err != nil {
		return nil, err
	}

	m := &nacMachine{
		engine:      engine,
		hw:          hw,
		entries:     make(map[uint64]nacShimEntry),
		symbols:     make(map[string]uint64),
		codeCursor:  shimBase,
		dataCursor:  shimBase + shimCodeSize,
		allocations: make(map[uint64]nacAllocation),
		cfObjects:   make(map[uint64]*cfObject),
	}

	cleanup := func(cause error) (*nacMachine, error) {
		m.close()
		return nil, cause
	}

	if err := engine.MemMap(returnAddress, pageSize); err != nil {
		return cleanup(err)
	}
	if err := engine.MemWrite(returnAddress, []byte{0xC3}); err != nil {
		return cleanup(err)
	}
	if err := engine.MemMap(shimBase, shimSize); err != nil {
		return cleanup(err)
	}
	if err := engine.MemMap(heapBase, heapSize); err != nil {
		return cleanup(err)
	}
	if err := engine.MemMap(stackBase, stackSize); err != nil {
		return cleanup(err)
	}

	if err := m.registerShims(); err != nil {
		return cleanup(err)
	}

	if err := img.Relocate(nacBase, m.resolveSymbol); err != nil {
		return cleanup(err)
	}
	if err := img.Load(engine); err != nil {
		return cleanup(err)
	}

	m.hook, err = engine.AddCodeHook(shimBase, shimBase+shimCodeSize-1, m.dispatch)
	if err != nil {
		return cleanup(err)
	}
	return m, nil
}

func (m *nacMachine) close() {
	if m.hook != nil {
		_ = m.hook.Close()
		m.hook = nil
	}
	if m.engine != nil {
		_ = m.engine.Close()
		m.engine = nil
	}
}

func (m *nacMachine) newCFString(v string) uint64 {
	m.cfNextID++
	h := cfHandleBase + m.cfNextID
	m.cfObjects[h] = &cfObject{kind: cfKindStr, strVal: v}
	return h
}

func (m *nacMachine) newCFData(v []byte) uint64 {
	m.cfNextID++
	h := cfHandleBase + m.cfNextID
	m.cfObjects[h] = &cfObject{kind: cfKindData, dataVal: bytes.Clone(v)}
	return h
}

func (m *nacMachine) newCFDict() uint64 {
	m.cfNextID++
	h := cfHandleBase + m.cfNextID
	m.cfObjects[h] = &cfObject{kind: cfKindDict, dictVal: make(map[string]uint64)}
	return h
}

func (m *nacMachine) readCFStringAny(ptr uint64) (string, error) {
	if ptr == 0 {
		return "", errors.New("null CFStringRef")
	}
	if ptr == 0xc3c3c3c3c3c3c3c3 {
		return "DADiskDescriptionVolumeUUIDKey", nil
	}
	if obj, ok := m.cfObjects[ptr]; ok {
		if obj.kind != cfKindStr {
			return "", fmt.Errorf("handle %#x is not CFString", ptr)
		}
		return obj.strVal, nil
	}
	hdr, err := m.engine.MemRead(ptr, 32)
	if err != nil {
		return "", fmt.Errorf("read static CFString at %#x: %w", ptr, err)
	}
	strPtr := binary.LittleEndian.Uint64(hdr[16:24])
	strLen := binary.LittleEndian.Uint64(hdr[24:32])
	if strLen > 4096 {
		return "", fmt.Errorf("CFString length %d too large", strLen)
	}
	if strLen == 0 {
		return "", nil
	}
	raw, err := m.engine.MemRead(strPtr, strLen)
	if err != nil {
		return "", fmt.Errorf("read CFString bytes at %#x: %w", strPtr, err)
	}
	return string(raw), nil
}

func (m *nacMachine) addFunction(name string, fn func() error) (uint64, error) {
	if addr, ok := m.symbols[name]; ok {
		return addr, nil
	}
	if m.codeCursor+shimSlotSize > shimBase+shimCodeSize {
		return 0, errors.New("shim code full")
	}
	addr := m.codeCursor
	m.codeCursor += shimSlotSize
	if err := m.engine.MemWrite(addr, []byte{0xC3}); err != nil {
		return 0, err
	}
	m.entries[addr] = nacShimEntry{name: name, handler: fn}
	m.symbols[name] = addr
	return addr, nil
}

func (m *nacMachine) addAliases(names []string, fn func() error) error {
	for _, n := range names {
		if _, err := m.addFunction(n, fn); err != nil {
			return err
		}
	}
	return nil
}

func (m *nacMachine) addData(name string, data []byte) (uint64, error) {
	if addr, ok := m.symbols[name]; ok {
		return addr, nil
	}
	m.dataCursor = alignUp(m.dataCursor, 8)
	if m.dataCursor+uint64(max(len(data), 8)) > shimBase+shimSize {
		return 0, errors.New("shim data full")
	}
	addr := m.dataCursor
	m.dataCursor += uint64(max(len(data), 8))
	if len(data) > 0 {
		if err := m.engine.MemWrite(addr, data); err != nil {
			return 0, err
		}
	}
	m.symbols[name] = addr
	return addr, nil
}

func (m *nacMachine) resolveSymbol(name string) (uint64, error) {
	if addr, ok := m.symbols[name]; ok {
		return addr, nil
	}
	return m.addFunction(name, func() error {
		return fmt.Errorf("unsupported guest import %s", name)
	})
}

func (m *nacMachine) dispatch(address uint64, _ uint32) {
	entry, ok := m.entries[address]
	if !ok {
		m.fail(fmt.Errorf("unknown shim address %#x", address))
		return
	}
	if err := entry.handler(); err != nil {
		m.fail(fmt.Errorf("%s: %w", entry.name, err))
	}
}

func (m *nacMachine) fail(err error) {
	if m.fault == nil {
		m.fault = err
	}
	_ = m.engine.Stop()
}

func (m *nacMachine) arg(idx int) (uint64, error) {
	regs := [...]int{
		unicorn.RegRDI,
		unicorn.RegRSI,
		unicorn.RegRDX,
		unicorn.RegRCX,
		unicorn.RegR8,
		unicorn.RegR9,
	}
	if idx >= 0 && idx < len(regs) {
		return m.engine.RegRead(regs[idx])
	}
	rsp, err := m.engine.RegRead(unicorn.RegRSP)
	if err != nil {
		return 0, err
	}
	return m.readUint64(rsp + 8 + uint64(idx-len(regs))*8)
}

func (m *nacMachine) setResult(v uint64) error {
	return m.engine.RegWrite(unicorn.RegRAX, v)
}

func (m *nacMachine) readUint32(addr uint64) (uint32, error) {
	b, err := m.engine.MemRead(addr, 4)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b), nil
}

func (m *nacMachine) writeUint32(addr uint64, v uint32) error {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	return m.engine.MemWrite(addr, b[:])
}

func (m *nacMachine) readUint64(addr uint64) (uint64, error) {
	b, err := m.engine.MemRead(addr, 8)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(b), nil
}

func (m *nacMachine) writeUint64(addr, v uint64) error {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], v)
	return m.engine.MemWrite(addr, b[:])
}

func (m *nacMachine) readCString(addr uint64) (string, error) {
	var buf []byte
	for len(buf) < 4096 {
		b, err := m.engine.MemRead(addr+uint64(len(buf)), 1)
		if err != nil {
			return "", err
		}
		if b[0] == 0 {
			return string(buf), nil
		}
		buf = append(buf, b[0])
	}
	return "", errors.New("c string too long")
}

func (m *nacMachine) allocate(size uint64) (uint64, error) {
	if size > maxGuestTransfer {
		return 0, fmt.Errorf("allocation %d too large", size)
	}
	reserved := alignUp(max(size, 1), 16)
	if m.heapCursor > heapSize || reserved > heapSize-m.heapCursor {
		return 0, errors.New("guest heap exhausted")
	}
	addr := heapBase + m.heapCursor
	m.heapCursor += reserved
	m.allocations[addr] = nacAllocation{size: size, reserved: reserved}
	return addr, nil
}

var nacZeroDataSymbols = []string{
	"_kCFAllocatorDefault",
	"_kCFAllocatorNull",
	"_kIOMasterPortDefault",
	"_kCFBooleanTrue",
	"_kCFBooleanFalse",
	"_kCFRunLoopDefaultMode",
	"_kCFTypeDictionaryKeyCallBacks",
	"_kCFTypeDictionaryValueCallBacks",
	"___CFConstantStringClassReference",
	"__NSConcreteGlobalBlock",
	"__NSConcreteStackBlock",
	"___objc_personality_v0",
	"__objc_empty_cache",
	"__objc_empty_vtable",
	"__dispatch_main_q",
}

type nacShimSpec struct {
	names []string
	fn    func() error
}

func (m *nacMachine) registerShims() error {
	var err error
	m.errnoAddr, err = m.addData("guest.errno", make([]byte, 8))
	if err != nil {
		return err
	}
	volKeyHandle := m.newCFString("DADiskDescriptionVolumeUUIDKey")
	var volKeyBuf [8]byte
	binary.LittleEndian.PutUint64(volKeyBuf[:], volKeyHandle)
	for _, spec := range []struct {
		name string
		data []byte
	}{
		{"___stack_chk_guard", []byte{0x4B, 0x91, 0x2E, 0x7A, 0xC3, 0x58, 0x1F, 0xD4}},
		{"_kDADiskDescriptionVolumeUUIDKey", volKeyBuf[:]},
	} {
		if _, err := m.addData(spec.name, spec.data); err != nil {
			return err
		}
	}
	for _, sym := range nacZeroDataSymbols {
		if _, err := m.addData(sym, make([]byte, 32)); err != nil {
			return err
		}
	}

	retConst := func(v uint64) func() error { return func() error { return m.setResult(v) } }
	specs := []nacShimSpec{
		{[]string{"_CFRelease", "_IOObjectRelease", "_free", "_floor"}, retConst(0)},
		{[]string{"_pthread_self", "_IORegistryEntryFromPath"}, retConst(1)},
		{[]string{"_DASessionCreate"}, retConst(201)},
		{[]string{"_DADiskCreateFromBSDName"}, retConst(202)},
		{[]string{"_IOServiceGetMatchingService"}, retConst(92)},
		{[]string{"_CFDataGetTypeID"}, retConst(uint64(cfKindData))},
		{[]string{"_CFStringGetTypeID"}, retConst(uint64(cfKindStr))},
		{[]string{"___error"}, func() error { return m.setResult(m.errnoAddr) }},
		{[]string{"___stack_chk_fail", "_abort", "dyld_stub_binder"}, func() error { return errors.New("guest aborted") }},
		{[]string{"_sysctlbyname"}, m.shimSysctlByName},
		{[]string{"_statfs", "_statfs$INODE64"}, m.shimStatFS},
		{[]string{"_malloc"}, m.shimMalloc},
		{[]string{"_calloc"}, m.shimCalloc},
		{[]string{"_realloc"}, m.shimRealloc},
		{[]string{"_memcpy", "_memmove", "___memcpy_chk"}, m.shimMemcpy},
		{[]string{"_memset", "___memset_chk"}, m.shimMemset},
		{[]string{"___bzero"}, m.shimBzero},
		{[]string{"_strlen"}, m.shimStrlen},
		{[]string{"_memcmp"}, m.shimMemcmp},
		{[]string{"_arc4random"}, m.shimArc4Random},
		{[]string{"_gettimeofday"}, m.shimGetTimeOfDay},
		{[]string{"_DADiskCopyDescription"}, m.shimDADiskCopyDescription},
		{[]string{"_IOServiceMatching"}, m.shimIOServiceMatching},
		{[]string{"_IOServiceGetMatchingServices"}, m.shimIOServiceGetMatchingServices},
		{[]string{"_IOIteratorNext"}, m.shimIOIteratorNext},
		{[]string{"_IORegistryEntryGetParentEntry"}, m.shimIORegistryEntryGetParentEntry},
		{[]string{"_IORegistryEntryCreateCFProperty"}, m.shimIORegistryEntryCreateCFProperty},
		{[]string{"_CFGetTypeID"}, m.shimCFGetTypeID},
		{[]string{"_CFDataGetLength"}, m.shimCFDataGetLength},
		{[]string{"_CFDataGetBytes"}, m.shimCFDataGetBytes},
		{[]string{"_CFDataGetBytePtr"}, m.shimCFDataGetBytePtr},
		{[]string{"_CFStringGetLength"}, m.shimCFStringGetLength},
		{[]string{"_CFStringGetMaximumSizeForEncoding"}, m.shimCFStringGetMaximumSizeForEncoding},
		{[]string{"_CFStringGetCString"}, m.shimCFStringGetCString},
		{[]string{"_CFUUIDCreateString"}, m.shimCFUUIDCreateString},
		{[]string{"_CFDictionaryCreateMutable"}, func() error { return m.setResult(m.newCFDict()) }},
		{[]string{"_CFDictionarySetValue"}, m.shimCFDictionarySetValue},
		{[]string{"_CFDictionaryGetValue"}, m.shimCFDictionaryGetValue},
		{[]string{"_CFRetain", "_CFMakeCollectable"}, m.shimReturnArg0},
	}
	for _, spec := range specs {
		if err := m.addAliases(spec.names, spec.fn); err != nil {
			return err
		}
	}
	return nil
}

func (m *nacMachine) shimReturnArg0() error {
	v, _ := m.arg(0)
	return m.setResult(v)
}

func (m *nacMachine) shimSysctlByName() error {
	namePtr, _ := m.arg(0)
	oldp, _ := m.arg(1)
	oldlenp, _ := m.arg(2)
	name, _ := m.readCString(namePtr)
	var oldLen uint64
	if oldlenp != 0 {
		oldLen, _ = m.readUint64(oldlenp)
	}
	var val []byte
	switch name {
	case "kern.osversion":
		osBuild := m.hw.OSBuild
		if osBuild == "" {
			osBuild = "22F8"
		}
		val = append([]byte(osBuild), 0)
	case "kern.osrevision":
		var rev [4]byte
		binary.LittleEndian.PutUint32(rev[:], 199506)
		val = rev[:]
	case "hw.model":
		model := m.hw.ProductName
		if model == "" {
			model = "MacBookAir8,1"
		}
		val = append([]byte(model), 0)
	case "kern.osrelease":
		val = append([]byte(darwinReleaseForOSBuild(m.hw.OSBuild)), 0)
	case "kern.ostype":
		val = append([]byte("Darwin"), 0)
	case "hw.machine":
		val = append([]byte("x86_64"), 0)
	}
	if len(val) > 0 {
		if oldlenp != 0 {
			_ = m.writeUint64(oldlenp, uint64(len(val)))
		}
		if oldp != 0 {
			if oldLen > 0 && uint64(len(val)) > oldLen {
				return m.setResult(^uint64(0))
			}
			if err := m.engine.MemWrite(oldp, val); err != nil {
				return err
			}
		}
	}
	return m.setResult(0)
}

func (m *nacMachine) shimStatFS() error {
	bufPtr, _ := m.arg(1)
	if bufPtr != 0 {
		buf := make([]byte, 2168)
		binary.LittleEndian.PutUint32(buf[0:4], 4096)
		binary.LittleEndian.PutUint32(buf[4:8], 1048576)
		copy(buf[72:88], "apfs\x00")
		copy(buf[88:1112], "/\x00")
		copy(buf[1112:2136], "/dev/disk1s1\x00")
		if err := m.engine.MemWrite(bufPtr, buf); err != nil {
			return err
		}
	}
	return m.setResult(0)
}

func (m *nacMachine) shimMalloc() error {
	sz, err := m.arg(0)
	if err != nil {
		return err
	}
	addr, err := m.allocate(sz)
	if err != nil {
		return err
	}
	return m.setResult(addr)
}

func (m *nacMachine) shimCalloc() error {
	cnt, err := m.arg(0)
	if err != nil {
		return err
	}
	sz, err := m.arg(1)
	if err != nil {
		return err
	}
	if cnt != 0 && sz > maxGuestTransfer/cnt {
		return errors.New("calloc overflow")
	}
	total := cnt * sz
	addr, err := m.allocate(total)
	if err != nil {
		return err
	}
	if total > 0 {
		if err := m.engine.MemWrite(addr, make([]byte, total)); err != nil {
			return err
		}
	}
	return m.setResult(addr)
}

func (m *nacMachine) shimRealloc() error {
	oldAddr, err := m.arg(0)
	if err != nil {
		return err
	}
	newSz, err := m.arg(1)
	if err != nil {
		return err
	}
	if oldAddr == 0 {
		addr, err := m.allocate(newSz)
		if err != nil {
			return err
		}
		return m.setResult(addr)
	}
	oldAlloc, ok := m.allocations[oldAddr]
	if ok && newSz <= oldAlloc.reserved {
		oldAlloc.size = newSz
		m.allocations[oldAddr] = oldAlloc
		return m.setResult(oldAddr)
	}
	newAddr, err := m.allocate(newSz)
	if err != nil {
		return err
	}
	if ok && oldAlloc.size > 0 {
		prev, err := m.engine.MemRead(oldAddr, min(oldAlloc.size, newSz))
		if err != nil {
			return err
		}
		if err := m.engine.MemWrite(newAddr, prev); err != nil {
			return err
		}
	}
	return m.setResult(newAddr)
}

func (m *nacMachine) shimMemcpy() error {
	dst, err := m.arg(0)
	if err != nil {
		return err
	}
	src, err := m.arg(1)
	if err != nil {
		return err
	}
	n, err := m.arg(2)
	if err != nil {
		return err
	}
	if n > maxGuestTransfer {
		return errors.New("memcpy size too large")
	}
	if n > 0 && dst != src {
		b, err := m.engine.MemRead(src, n)
		if err != nil {
			return err
		}
		if err := m.engine.MemWrite(dst, b); err != nil {
			return err
		}
	}
	return m.setResult(dst)
}

func (m *nacMachine) shimMemset() error {
	dst, err := m.arg(0)
	if err != nil {
		return err
	}
	c, err := m.arg(1)
	if err != nil {
		return err
	}
	n, err := m.arg(2)
	if err != nil {
		return err
	}
	if n > maxGuestTransfer {
		return errors.New("memset size too large")
	}
	if n > 0 {
		if err := m.engine.MemWrite(dst, bytes.Repeat([]byte{byte(c)}, int(n))); err != nil {
			return err
		}
	}
	return m.setResult(dst)
}

func (m *nacMachine) shimBzero() error {
	dst, err := m.arg(0)
	if err != nil {
		return err
	}
	n, err := m.arg(1)
	if err != nil {
		return err
	}
	if n > maxGuestTransfer {
		return errors.New("bzero size too large")
	}
	if n > 0 {
		if err := m.engine.MemWrite(dst, make([]byte, n)); err != nil {
			return err
		}
	}
	return m.setResult(0)
}

func (m *nacMachine) shimStrlen() error {
	p, err := m.arg(0)
	if err != nil {
		return err
	}
	s, err := m.readCString(p)
	if err != nil {
		return err
	}
	return m.setResult(uint64(len(s)))
}

func (m *nacMachine) shimMemcmp() error {
	a, _ := m.arg(0)
	b, _ := m.arg(1)
	n, _ := m.arg(2)
	if n == 0 {
		return m.setResult(0)
	}
	if n > maxGuestTransfer {
		return errors.New("memcmp too large")
	}
	ba, err := m.engine.MemRead(a, n)
	if err != nil {
		return err
	}
	bb, err := m.engine.MemRead(b, n)
	if err != nil {
		return err
	}
	return m.setResult(uint64(int64(bytes.Compare(ba, bb))))
}

func (m *nacMachine) shimArc4Random() error {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return m.setResult(uint64(binary.LittleEndian.Uint32(b[:])))
}

func (m *nacMachine) shimGetTimeOfDay() error {
	tv, _ := m.arg(0)
	tz, _ := m.arg(1)
	now := time.Now()
	if tv != 0 {
		var b [16]byte
		binary.LittleEndian.PutUint64(b[0:8], uint64(now.Unix()))
		binary.LittleEndian.PutUint32(b[8:12], uint32(now.Nanosecond()/1000))
		if err := m.engine.MemWrite(tv, b[:]); err != nil {
			return err
		}
	}
	if tz != 0 {
		if err := m.engine.MemWrite(tz, make([]byte, 8)); err != nil {
			return err
		}
	}
	return m.setResult(0)
}

func (m *nacMachine) shimDADiskCopyDescription() error {
	d := m.newCFDict()
	m.cfObjects[d].dictVal["DADiskDescriptionVolumeUUIDKey"] = m.newCFString(m.hw.RootDiskUUID)
	return m.setResult(d)
}

func (m *nacMachine) shimIOServiceMatching() error {
	p, err := m.arg(0)
	if err != nil {
		return err
	}
	name, err := m.readCString(p)
	if err != nil {
		return err
	}
	d := m.newCFDict()
	m.cfObjects[d].dictVal["IOProviderClass"] = m.newCFString(name)
	return m.setResult(d)
}

func (m *nacMachine) shimIOServiceGetMatchingServices() error {
	outIter, err := m.arg(2)
	if err != nil {
		return err
	}
	if outIter == 0 {
		return errors.New("null IOServiceGetMatchingServices out")
	}
	m.ethIterPending = true
	if err := m.writeUint32(outIter, 93); err != nil {
		return err
	}
	return m.setResult(0)
}

func (m *nacMachine) shimIOIteratorNext() error {
	if m.ethIterPending {
		m.ethIterPending = false
		return m.setResult(94)
	}
	return m.setResult(0)
}

func (m *nacMachine) shimIORegistryEntryGetParentEntry() error {
	entry, _ := m.arg(0)
	parentPtr, err := m.arg(2)
	if err != nil {
		return err
	}
	if parentPtr == 0 {
		return errors.New("null parentPtr")
	}
	if err := m.writeUint32(parentPtr, uint32(entry)+100); err != nil {
		return err
	}
	return m.setResult(0)
}

func (m *nacMachine) shimIORegistryEntryCreateCFProperty() error {
	keyPtr, err := m.arg(1)
	if err != nil {
		return err
	}
	key, err := m.readCFStringAny(keyPtr)
	if err != nil {
		return err
	}
	var h uint64
	switch key {
	case "IOPlatformSerialNumber":
		h = m.newCFString(m.hw.Serial)
	case "IOPlatformUUID":
		h = m.newCFString(m.hw.PlatformUUID)
	case "IOMACAddress":
		h = m.newCFData(m.hw.MAC[:])
	case "4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14:ROM":
		h = m.newCFData(m.hw.ROM[:])
	case "4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14:MLB":
		h = m.newCFData([]byte(m.hw.MLB))
	case "product-name":
		h = m.newCFData(append([]byte(m.hw.ProductName), 0))
	case "board-id":
		h = m.newCFData(append([]byte(m.hw.BoardID), 0))
	case "Gq3489ugfi":
		h = m.newCFData(m.hw.SerialEnc[:])
	case "Fyp98tpgj":
		h = m.newCFData(m.hw.PlatformUUIDEnc[:])
	case "kbjfrfpoJU":
		h = m.newCFData(m.hw.RootDiskUUIDEnc[:])
	case "oycqAZloTNDm":
		h = m.newCFData(m.hw.ROMEnc[:])
	case "abKPld1EcMni":
		h = m.newCFData(m.hw.MLBEnc[:])
	}
	return m.setResult(h)
}

func (m *nacMachine) shimCFGetTypeID() error {
	h, _ := m.arg(0)
	if obj, ok := m.cfObjects[h]; ok {
		return m.setResult(uint64(obj.kind))
	}
	return m.setResult(uint64(cfKindStr))
}

func (m *nacMachine) lookupCFData(h uint64) (*cfObject, error) {
	obj, ok := m.cfObjects[h]
	if !ok || obj.kind != cfKindData {
		return nil, fmt.Errorf("invalid CFData %#x", h)
	}
	return obj, nil
}

func (m *nacMachine) lookupCFDict(h uint64) (*cfObject, error) {
	obj, ok := m.cfObjects[h]
	if !ok || obj.kind != cfKindDict {
		return nil, fmt.Errorf("invalid CFDict %#x", h)
	}
	return obj, nil
}

func (m *nacMachine) shimCFDataGetLength() error {
	h, _ := m.arg(0)
	obj, err := m.lookupCFData(h)
	if err != nil {
		return err
	}
	return m.setResult(uint64(len(obj.dataVal)))
}

func (m *nacMachine) shimCFDataGetBytes() error {
	h, _ := m.arg(0)
	loc, _ := m.arg(1)
	length, _ := m.arg(2)
	bufPtr, _ := m.arg(3)
	obj, err := m.lookupCFData(h)
	if err != nil {
		return err
	}
	if loc > uint64(len(obj.dataVal)) {
		return errors.New("CFDataGetBytes loc out of range")
	}
	end := min(loc+length, uint64(len(obj.dataVal)))
	if end > loc {
		if err := m.engine.MemWrite(bufPtr, obj.dataVal[loc:end]); err != nil {
			return err
		}
	}
	return m.setResult(0)
}

func (m *nacMachine) shimCFDataGetBytePtr() error {
	h, _ := m.arg(0)
	obj, err := m.lookupCFData(h)
	if err != nil {
		return err
	}
	if obj.dataAddr == 0 {
		addr, err := m.allocate(uint64(max(len(obj.dataVal), 1)))
		if err != nil {
			return err
		}
		if len(obj.dataVal) > 0 {
			if err := m.engine.MemWrite(addr, obj.dataVal); err != nil {
				return err
			}
		}
		obj.dataAddr = addr
	}
	return m.setResult(obj.dataAddr)
}

func (m *nacMachine) shimCFStringGetLength() error {
	h, _ := m.arg(0)
	s, err := m.readCFStringAny(h)
	if err != nil {
		return err
	}
	return m.setResult(uint64(len(s)))
}

func (m *nacMachine) shimCFStringGetMaximumSizeForEncoding() error {
	length, _ := m.arg(0)
	return m.setResult(length*4 + 1)
}

func (m *nacMachine) shimCFStringGetCString() error {
	h, _ := m.arg(0)
	bufPtr, _ := m.arg(1)
	bufSize, _ := m.arg(2)
	s, err := m.readCFStringAny(h)
	if err != nil {
		return err
	}
	if bufPtr == 0 || bufSize < uint64(len(s))+1 {
		return m.setResult(0)
	}
	if err := m.engine.MemWrite(bufPtr, append([]byte(s), 0)); err != nil {
		return err
	}
	return m.setResult(1)
}

func (m *nacMachine) shimCFUUIDCreateString() error {
	uuidArg, _ := m.arg(1)
	return m.setResult(uuidArg)
}

func (m *nacMachine) shimCFDictionarySetValue() error {
	d, _ := m.arg(0)
	k, _ := m.arg(1)
	v, _ := m.arg(2)
	obj, err := m.lookupCFDict(d)
	if err != nil {
		return err
	}
	ks, err := m.readCFStringAny(k)
	if err != nil {
		return err
	}
	obj.dictVal[ks] = v
	return m.setResult(0)
}

func (m *nacMachine) shimCFDictionaryGetValue() error {
	d, _ := m.arg(0)
	k, _ := m.arg(1)
	obj, err := m.lookupCFDict(d)
	if err != nil {
		return err
	}
	ks, err := m.readCFStringAny(k)
	if err != nil {
		return err
	}
	return m.setResult(obj.dictVal[ks])
}

func (m *nacMachine) callGuest(fnAddr uint64, args ...uint64) (uint64, error) {
	regs := [...]int{
		unicorn.RegRDI,
		unicorn.RegRSI,
		unicorn.RegRDX,
		unicorn.RegRCX,
		unicorn.RegR8,
		unicorn.RegR9,
	}
	for i, r := range regs {
		var v uint64
		if i < len(args) {
			v = args[i]
		}
		if err := m.engine.RegWrite(r, v); err != nil {
			return 0, err
		}
	}
	extra := max(len(args)-len(regs), 0)
	sp := stackEnd - uint64(extra+1)*8
	if sp%16 != 8 {
		sp -= 8
	}
	if err := m.writeUint64(sp, returnAddress); err != nil {
		return 0, err
	}
	for i := range extra {
		if err := m.writeUint64(sp+8+uint64(i)*8, args[len(regs)+i]); err != nil {
			return 0, err
		}
	}
	if err := m.engine.RegWrite(unicorn.RegRSP, sp); err != nil {
		return 0, err
	}
	m.fault = nil
	if err := m.engine.StartBounded(fnAddr, returnAddress, 15*time.Second, 0); err != nil {
		if m.fault != nil {
			return 0, m.fault
		}
		return 0, err
	}
	if m.fault != nil {
		return 0, m.fault
	}
	rip, err := m.engine.RegRead(unicorn.RegRIP)
	if err != nil {
		return 0, err
	}
	if rip != returnAddress {
		return 0, fmt.Errorf("guest stopped at %#x", rip)
	}
	return m.engine.RegRead(unicorn.RegRAX)
}

func (m *nacMachine) allocZero8() (uint64, error) {
	p, err := m.allocate(8)
	if err != nil {
		return 0, err
	}
	if err := m.writeUint64(p, 0); err != nil {
		return 0, err
	}
	return p, nil
}

func (m *nacMachine) nacInit(cert []byte) (uint64, []byte, error) {
	certPtr, err := m.allocate(uint64(len(cert)))
	if err != nil {
		return 0, nil, err
	}
	if err := m.engine.MemWrite(certPtr, cert); err != nil {
		return 0, nil, err
	}
	outCtx, err := m.allocZero8()
	if err != nil {
		return 0, nil, err
	}
	outReqPtr, err := m.allocZero8()
	if err != nil {
		return 0, nil, err
	}
	outReqLen, err := m.allocZero8()
	if err != nil {
		return 0, nil, err
	}

	ret, err := m.callGuest(nacBase+offsetNACInit, certPtr, uint64(len(cert)), outCtx, outReqPtr, outReqLen)
	if err != nil {
		return 0, nil, err
	}
	if rc := int32(uint32(ret)); rc != 0 {
		return 0, nil, fmt.Errorf("NACInit status=%d", rc)
	}
	ctxAddr, err := m.readUint64(outCtx)
	if err != nil {
		return 0, nil, err
	}
	reqPtr, err := m.readUint64(outReqPtr)
	if err != nil {
		return 0, nil, err
	}
	reqLen32, err := m.readUint32(outReqLen)
	if err != nil {
		return 0, nil, err
	}
	reqLen := uint64(reqLen32)
	if ctxAddr == 0 || reqPtr == 0 || reqLen == 0 || reqLen > 65536 {
		return 0, nil, fmt.Errorf("NACInit invalid outputs ctx=%#x ptr=%#x len=%d", ctxAddr, reqPtr, reqLen)
	}
	reqBytes, err := m.engine.MemRead(reqPtr, reqLen)
	if err != nil {
		return 0, nil, err
	}
	return ctxAddr, reqBytes, nil
}

func (m *nacMachine) nacKeyEstablishment(ctxAddr uint64, sessionInfo []byte) error {
	respPtr, err := m.allocate(uint64(len(sessionInfo)))
	if err != nil {
		return err
	}
	if err := m.engine.MemWrite(respPtr, sessionInfo); err != nil {
		return err
	}
	ret, err := m.callGuest(nacBase+offsetNACKeyEstablishment, ctxAddr, respPtr, uint64(len(sessionInfo)))
	if err != nil {
		return err
	}
	if rc := int32(uint32(ret)); rc != 0 {
		return fmt.Errorf("NACKeyEstablishment status=%d", rc)
	}
	return nil
}

func (m *nacMachine) nacSign(ctxAddr uint64) ([]byte, error) {
	outValPtr, err := m.allocZero8()
	if err != nil {
		return nil, err
	}
	outValLen, err := m.allocZero8()
	if err != nil {
		return nil, err
	}
	ret, err := m.callGuest(nacBase+offsetNACSign, ctxAddr, 0, 0, outValPtr, outValLen)
	if err != nil {
		return nil, err
	}
	if rc := int32(uint32(ret)); rc != 0 {
		return nil, fmt.Errorf("NACSign status=%d", rc)
	}
	valPtr, err := m.readUint64(outValPtr)
	if err != nil {
		return nil, err
	}
	valLen32, err := m.readUint32(outValLen)
	if err != nil {
		return nil, err
	}
	valLen := uint64(valLen32)
	if valPtr == 0 || valLen == 0 || valLen > 65536 {
		return nil, fmt.Errorf("NACSign invalid outputs ptr=%#x len=%d", valPtr, valLen)
	}
	return m.engine.MemRead(valPtr, valLen)
}

func min(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}

func max[T ~int | ~uint64](a, b T) T {
	if a > b {
		return a
	}
	return b
}
