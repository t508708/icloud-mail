package systemupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	checkTimeout = 12 * time.Second
	cacheTTL     = 15 * time.Minute
	metadataMax  = 2 << 20
)

type Release struct {
	LatestVersion string  `json:"latest_version"`
	ReleaseTitle  string  `json:"release_title"`
	ReleaseNotes  string  `json:"release_notes"`
	PublishedAt   string  `json:"published_at"`
	ReleaseURL    string  `json:"release_url"`
	CheckedAt     string  `json:"checked_at"`
	CheckStatus   string  `json:"check_status"`
	CheckMessage  string  `json:"check_message"`
	Assets        []Asset `json:"assets"`
}

type Asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

var (
	errRemote       = errors.New("请填写有效的公网 HTTPS 更新地址，地址中请勿包含账号或密码")
	dnsLabel        = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	numericLabel    = regexp.MustCompile(`^([0-9]+|0[xX][a-fA-F0-9]*)$`)
	globalIPv6      = netip.MustParsePrefix("2000::/3")
	blockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
	}
)

func publicIP(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (!ip.Is4() && !globalIPv6.Contains(ip)) {
		return false
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func validDestination(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(u.String(), "\\ \r\n\t") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicIP(ip) && ip.Is6() == strings.HasPrefix(u.Host, "[")
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || strings.ContainsAny(u.Host, "[]") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	// Browsers also accept shortened, octal and hexadecimal IPv4 literals.
	last := strings.ToLower(labels[len(labels)-1])
	return last != "localhost" && last != "local" && last != "internal" && !numericLabel.MatchString(last)
}

func parsePublicURL(raw string) (*url.URL, error) {
	if len(raw) > 8192 || strings.ContainsAny(raw, "\\ \t\r\n#") {
		return nil, errRemote
	}
	u, err := url.Parse(raw)
	if err != nil || !validDestination(u) {
		return nil, errRemote
	}
	return u, nil
}

func dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errRemote
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errRemote
	}
	// Reject mixed answers before dialing. Pin the checked IP without a second lookup.
	for i, ip := range ips {
		ips[i] = ip.Unmap()
		if !publicIP(ips[i]) {
			return nil, errRemote
		}
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	for _, ip := range ips {
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil || ctx.Err() != nil {
			return conn, dialErr
		}
		err = dialErr
	}
	return nil, err
}

type remoteTransport struct{ *http.Transport }

func (t remoteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !validDestination(req.URL) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errRemote
	}
	return t.Transport.RoundTrip(req)
}

// NewClient applies the same destination checks to metadata and binary downloads.
func NewClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = checkTimeout
	}
	return &http.Client{
		Timeout: timeout,
		Transport: remoteTransport{&http.Transport{
			DialContext:            dialPublic,
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    6 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
		}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || !validDestination(req.URL) {
				return errRemote
			}
			req.Header.Del("Referer")
			return nil
		},
	}
}

type releaseSource struct {
	endpoint string
	page     string
	proxy    string
	manifest string
}

var repoPath = regexp.MustCompile(`^/([a-zA-Z0-9_.-]+)/([a-zA-Z0-9_.-]+)(/releases(/latest)?)?/?$`)

// ValidateRemote checks a configured URL without making any network requests.
func ValidateRemote(raw string) error {
	_, err := resolveSource(raw)
	return err
}

func resolveSource(raw string) (releaseSource, error) {
	u, err := parsePublicURL(raw)
	if err != nil {
		return releaseSource{}, err
	}
	origin := "https://" + u.Host
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	path := u.EscapedPath()
	var proxy string
	if prefix, inner, ok := strings.Cut(path, "/https://"); ok {
		if !strings.HasPrefix(inner, "github.com/") {
			return releaseSource{}, errRemote
		}
		proxy = origin + prefix + "/"
		host, path = "github.com", strings.TrimPrefix(inner, "github.com")
	}

	var apiPrefix, query string
	switch {
	case host == "github.com":
		origin = "https://github.com"
		apiPrefix = "https://api.github.com/repos"
	case host == "api.github.com" && strings.HasPrefix(path, "/repos/"):
		origin = "https://github.com"
		apiPrefix = "https://api.github.com/repos"
		path = strings.TrimPrefix(path, "/repos")
		query = u.RawQuery
	case strings.HasPrefix(path, "/api/v1/repos/"):
		apiPrefix = origin + "/api/v1/repos"
		path = strings.TrimPrefix(path, "/api/v1/repos")
		query = u.RawQuery
	}

	match := repoPath.FindStringSubmatch(path)
	if match == nil {
		if apiPrefix != "" {
			return releaseSource{}, errRemote
		}
		return releaseSource{endpoint: raw, page: raw}, nil
	}
	owner, repo := match[1], strings.TrimSuffix(match[2], ".git")
	if owner == "." || owner == ".." || repo == "" || repo == "." || repo == ".." {
		return releaseSource{}, errRemote
	}
	slug := "/" + owner + "/" + repo
	src := releaseSource{page: origin + slug + "/releases", proxy: proxy}
	if apiPrefix == "" {
		// A two-segment path may also be a custom JSON endpoint.
		if match[3] == "" && !strings.HasSuffix(match[2], ".git") {
			if strings.HasSuffix(repo, ".json") || u.RawQuery != "" {
				return releaseSource{endpoint: raw, page: raw}, nil
			}
			src.manifest = raw
		}
		apiPrefix = origin + "/api/v1/repos"
	}
	src.endpoint = apiPrefix + slug + "/releases/latest"
	if query != "" {
		src.endpoint += "?" + query
	}
	return src, nil
}

type releaseMetadata struct {
	TagName     string `json:"tag_name"`
	Version     string `json:"version"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Assets      []struct {
		Asset
		BrowserURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (src releaseSource) decode(data []byte) Release {
	var meta releaseMetadata
	if json.Unmarshal(data, &meta) != nil {
		return src.failure("invalid_manifest", "远端返回的版本清单不是有效的 Release JSON")
	}
	version := strings.TrimSpace(meta.TagName)
	if version == "" {
		version = strings.TrimSpace(meta.Version)
	}
	if version == "" {
		return src.failure("invalid_manifest", "远端版本清单缺少 tag_name 或 version")
	}
	r := Release{
		LatestVersion: version,
		ReleaseTitle:  meta.Name,
		ReleaseNotes:  meta.Body,
		PublishedAt:   meta.PublishedAt,
		ReleaseURL:    src.page,
		Assets:        []Asset{},
		CheckStatus:   "ok",
		CheckMessage:  "版本检查完成",
	}
	if _, err := parsePublicURL(meta.HTMLURL); err == nil {
		r.ReleaseURL = meta.HTMLURL
	}
	urlBudget := metadataMax
	for _, item := range meta.Assets {
		asset := item.Asset
		if item.BrowserURL != "" {
			asset.URL = item.BrowserURL
		}
		u, err := parsePublicURL(asset.URL)
		if err != nil || strings.TrimSpace(asset.Name) == "" || asset.Size < 0 {
			continue
		}
		if src.proxy != "" && strings.EqualFold(u.Host, "github.com") {
			asset.URL = src.proxy + asset.URL
		}
		urlBudget -= len(asset.URL)
		if urlBudget < 0 {
			return src.failure("error", "远端发布文件的下载地址总长度超过 2 MiB")
		}
		r.Assets = append(r.Assets, asset)
	}
	return r
}

func (src releaseSource) failure(status, message string) Release {
	return Release{ReleaseURL: src.page, Assets: []Asset{}, CheckStatus: status, CheckMessage: message}
}

func (src releaseSource) fetch(ctx context.Context, client *http.Client) Release {
	r := src.request(ctx, client)
	if r.CheckStatus == "invalid_manifest" {
		r.CheckStatus = "error"
	} else if r.CheckStatus != "no_release" {
		return r
	}
	if src.manifest == "" {
		return r
	}
	// Some custom hosts serve their HTML landing page for unknown API paths.
	manifest := releaseSource{endpoint: src.manifest, page: src.manifest}
	direct := manifest.request(ctx, client)
	if direct.CheckStatus == "ok" || direct.CheckStatus == "rate_limited" {
		return direct
	}
	return r
}

func (src releaseSource) request(ctx context.Context, client *http.Client) Release {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.endpoint, nil)
	if err != nil {
		return src.failure("error", errRemote.Error())
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "icloud-mail-update")
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errRemote) {
			return src.failure("error", "更新地址或跳转目标不符合公网 HTTPS 访问要求")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return src.failure("error", "检查更新超时，请稍后重试")
		}
		return src.failure("error", "访问更新地址失败，请检查地址和网络连接")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return src.failure("no_release", "远端仓库暂未发布 Release 版本")
	case http.StatusForbidden, http.StatusTooManyRequests:
		return src.failure("rate_limited", "远端限制了访问，请稍后重试或检查仓库访问权限")
	case http.StatusOK:
	default:
		return src.failure("error", "远端版本检查失败（HTTP "+strconv.Itoa(resp.StatusCode)+"）")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, metadataMax+1))
	if err != nil {
		return src.failure("error", "读取远端版本清单失败，请稍后重试")
	}
	if len(data) > metadataMax {
		return src.failure("error", "远端版本清单超过 2 MiB")
	}
	return src.decode(data)
}

type remoteCheck struct {
	raw     string
	done    chan struct{}
	expires time.Time
	result  Release
}

var releaseCache struct {
	sync.Mutex
	current *remoteCheck
}

// Invalidate detaches in-flight requests so they cannot repopulate the cache.
func Invalidate() {
	releaseCache.Lock()
	releaseCache.current = nil
	releaseCache.Unlock()
}

func (c *remoteCheck) copyResult() Release {
	r := c.result
	r.Assets = slices.Clone(r.Assets)
	return r
}

// Check coalesces concurrent requests for the same effective remote.
func Check(ctx context.Context, raw string, force bool) Release {
	src, err := resolveSource(raw)
	if err != nil {
		r := src.failure("error", err.Error())
		r.CheckedAt = time.Now().UTC().Format(time.RFC3339)
		return r
	}
	releaseCache.Lock()
	c := releaseCache.current
	if c != nil && c.raw == raw && (c.expires.IsZero() || !force && time.Now().Before(c.expires)) {
		releaseCache.Unlock()
		select {
		case <-c.done:
			return c.copyResult()
		case <-ctx.Done():
			r := src.failure("error", "版本检查已取消")
			r.CheckedAt = time.Now().UTC().Format(time.RFC3339)
			return r
		}
	}
	c = &remoteCheck{raw: raw, done: make(chan struct{})}
	releaseCache.current = c
	releaseCache.Unlock()

	requestCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	c.result = src.fetch(requestCtx, NewClient(checkTimeout))
	now := time.Now()
	c.result.CheckedAt = now.UTC().Format(time.RFC3339)
	releaseCache.Lock()
	c.expires = now.Add(cacheTTL)
	if ctx.Err() != nil && releaseCache.current == c {
		releaseCache.current = nil
	}
	close(c.done)
	releaseCache.Unlock()
	return c.copyResult()
}
