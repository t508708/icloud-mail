package apple

import (
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// PersistentCookie is the JSON-safe representation retained alongside a
// Session. Domain, path and host-only semantics are preserved across restarts.
type PersistentCookie struct {
	Name     string        `json:"name"`
	Value    string        `json:"value"`
	Domain   string        `json:"domain"`
	Path     string        `json:"path"`
	HostOnly bool          `json:"host_only,omitempty"`
	Expires  time.Time     `json:"expires,omitempty"`
	Secure   bool          `json:"secure,omitempty"`
	HTTPOnly bool          `json:"http_only,omitempty"`
	SameSite http.SameSite `json:"same_site,omitempty"`
}

// PersistentJar delegates RFC cookie matching to net/http/cookiejar while
// retaining enough metadata to export and restore the jar.
type PersistentJar struct {
	mu      sync.Mutex
	jar     *cookiejar.Jar
	records map[string]PersistentCookie
}

// NewPersistentJar constructs a standard-library cookie jar with the Public
// Suffix List enabled and imports the supplied persisted cookies.
func NewPersistentJar(cookies []PersistentCookie) (*PersistentJar, error) {
	jar, err := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	if err != nil {
		return nil, fmt.Errorf("%w: create cookie jar: %v", ErrInvalidSession, err)
	}
	result := &PersistentJar{jar: jar, records: make(map[string]PersistentCookie)}
	if err := result.Import(cookies); err != nil {
		return nil, err
	}
	return result, nil
}

// Cookies implements http.CookieJar.
func (j *PersistentJar) Cookies(u *url.URL) []*http.Cookie {
	if j == nil || j.jar == nil {
		return nil
	}
	return j.jar.Cookies(u)
}

// SetCookies implements http.CookieJar and updates the exportable metadata only
// for cookies that pass RFC 6265 domain-matching and Public Suffix List checks.
func (j *PersistentJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if j == nil || j.jar == nil || u == nil {
		return
	}
	reqHost := normalizeCookieDomain(u.Hostname())
	if reqHost == "" {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	accepted := make([]*http.Cookie, 0, len(cookies))
	var mirrorDeletes []*http.Cookie
	for _, cookie := range cookies {
		if cookie == nil || cookie.Name == "" {
			continue
		}
		record, ok := persistentCookieFromHTTP(u, reqHost, cookie, now)
		if !ok {
			continue
		}
		if err := validatePersistentCookie(record); err != nil {
			continue
		}
		accepted = append(accepted, cookie)
		key := cookieRecordKey(record)
		if cookie.MaxAge < 0 || (!record.Expires.IsZero() && !record.Expires.After(now)) {
			// Delete both host-only and domain-scoped variants for the same
			// domain/path/name (and the request host variant when applicable) so
			// a server deletion cannot leave a stale variant behind to resurrect
			// on restart.
			delete(j.records, key)
			alt := record
			alt.HostOnly = !record.HostOnly
			if _, existed := j.records[cookieRecordKey(alt)]; existed {
				delete(j.records, cookieRecordKey(alt))
				if alt.HostOnly {
					mirrorDeletes = append(mirrorDeletes, &http.Cookie{
						Name:   alt.Name,
						Path:   alt.Path,
						MaxAge: -1,
					})
				} else if cookieDomainAllowed(reqHost, alt.Domain, false) {
					mirrorDeletes = append(mirrorDeletes, &http.Cookie{
						Name:   alt.Name,
						Domain: "." + alt.Domain,
						Path:   alt.Path,
						MaxAge: -1,
					})
				}
			}
			if !record.HostOnly && reqHost != record.Domain {
				hostRec := record
				hostRec.Domain = reqHost
				hostRec.HostOnly = true
				if _, existed := j.records[cookieRecordKey(hostRec)]; existed {
					delete(j.records, cookieRecordKey(hostRec))
					mirrorDeletes = append(mirrorDeletes, &http.Cookie{
						Name:   hostRec.Name,
						Path:   hostRec.Path,
						MaxAge: -1,
					})
				}
			}
			continue
		}
		j.records[key] = record
	}
	if len(accepted) > 0 {
		j.jar.SetCookies(u, accepted)
	}
	if len(mirrorDeletes) > 0 {
		j.jar.SetCookies(u, mirrorDeletes)
	}
}

// Export returns a stable, deep copy suitable for JSON persistence.
func (j *PersistentJar) Export() []PersistentCookie {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	result := make([]PersistentCookie, 0, len(j.records))
	for key, cookie := range j.records {
		if !cookie.Expires.IsZero() && !cookie.Expires.After(now) {
			delete(j.records, key)
			continue
		}
		result = append(result, cookie)
	}
	sort.Slice(result, func(i, k int) bool {
		return cookieRecordKey(result[i]) < cookieRecordKey(result[k])
	})
	return result
}

// Import restores cookies without extending their original expiry.
func (j *PersistentJar) Import(cookies []PersistentCookie) error {
	if j == nil || j.jar == nil {
		return fmt.Errorf("%w: empty cookie jar", ErrInvalidSession)
	}
	now := time.Now()
	for _, saved := range cookies {
		if err := validatePersistentCookie(saved); err != nil {
			return err
		}
		if !saved.Expires.IsZero() && !saved.Expires.After(now) {
			continue
		}
		host := normalizeCookieDomain(saved.Domain)
		u := &url.URL{Scheme: "https", Host: host, Path: saved.Path}
		cookie := &http.Cookie{
			Name:     saved.Name,
			Value:    saved.Value,
			Path:     saved.Path,
			Expires:  saved.Expires,
			Secure:   saved.Secure,
			HttpOnly: saved.HTTPOnly,
			SameSite: saved.SameSite,
		}
		if !saved.HostOnly {
			cookie.Domain = "." + host
		}
		j.SetCookies(u, []*http.Cookie{cookie})
	}
	return nil
}

func normalizeCookieDomain(raw string) string {
	domain := strings.ToLower(strings.TrimSpace(raw))
	domain = strings.TrimPrefix(domain, ".")
	domain = strings.TrimSuffix(domain, ".")
	return domain
}

func isPublicSuffixDomain(domain string) bool {
	if domain == "" {
		return true
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(domain); err != nil {
		return true
	}
	ps, _ := publicsuffix.PublicSuffix(domain)
	return ps == domain
}

func cookieDomainAllowed(reqHost, cookieDomain string, hostOnly bool) bool {
	reqHost = normalizeCookieDomain(reqHost)
	cookieDomain = normalizeCookieDomain(cookieDomain)
	if reqHost == "" || cookieDomain == "" {
		return false
	}
	if hostOnly {
		return reqHost == cookieDomain
	}
	// RFC 6265 §5.1.3 & §5.3: IP literals cannot carry Domain cookies, and
	// Domain cookies must never be scoped to a public suffix.
	if net.ParseIP(reqHost) != nil || net.ParseIP(cookieDomain) != nil {
		return false
	}
	if isPublicSuffixDomain(cookieDomain) {
		return false
	}
	return reqHost == cookieDomain || strings.HasSuffix(reqHost, "."+cookieDomain)
}

func persistentCookieFromHTTP(u *url.URL, reqHost string, cookie *http.Cookie, now time.Time) (PersistentCookie, bool) {
	rawDomain := strings.TrimSpace(cookie.Domain)
	hostOnly := rawDomain == ""
	domain := reqHost
	if !hostOnly {
		if strings.HasPrefix(rawDomain, "..") || strings.Contains(rawDomain, "..") {
			return PersistentCookie{}, false
		}
		domain = normalizeCookieDomain(rawDomain)
		if !cookieDomainAllowed(reqHost, domain, false) {
			return PersistentCookie{}, false
		}
	}
	path := cookie.Path
	if path == "" || path[0] != '/' {
		path = defaultCookiePath(u.Path)
	}
	expires := cookie.Expires
	if cookie.MaxAge > 0 {
		expires = now.Add(time.Duration(cookie.MaxAge) * time.Second)
	}
	return PersistentCookie{
		Name:     cookie.Name,
		Value:    cookie.Value,
		Domain:   domain,
		Path:     path,
		HostOnly: hostOnly,
		Expires:  expires,
		Secure:   cookie.Secure,
		HTTPOnly: cookie.HttpOnly,
		SameSite: cookie.SameSite,
	}, true
}

func validatePersistentCookie(cookie PersistentCookie) error {
	domain := normalizeCookieDomain(cookie.Domain)
	if cookie.Name == "" || strings.ContainsAny(cookie.Name, "\x00\r\n;,") {
		return fmt.Errorf("%w: invalid cookie name", ErrInvalidSession)
	}
	if strings.ContainsAny(cookie.Value, "\x00\r\n;") {
		return fmt.Errorf("%w: invalid cookie value", ErrInvalidSession)
	}
	if domain == "" || strings.ContainsAny(domain, "\x00\r\n/:@") || strings.Contains(domain, "..") {
		return fmt.Errorf("%w: invalid cookie domain", ErrInvalidSession)
	}
	if !cookie.HostOnly {
		if net.ParseIP(domain) != nil || isPublicSuffixDomain(domain) {
			return fmt.Errorf("%w: invalid cookie public suffix domain", ErrInvalidSession)
		}
	}
	if cookie.Path == "" || cookie.Path[0] != '/' || strings.ContainsAny(cookie.Path, "\x00\r\n") {
		return fmt.Errorf("%w: invalid cookie path", ErrInvalidSession)
	}
	return nil
}

func cookieRecordKey(cookie PersistentCookie) string {
	return fmt.Sprintf("%t\x00%s\x00%s\x00%s", cookie.HostOnly, normalizeCookieDomain(cookie.Domain), cookie.Path, cookie.Name)
}

func defaultCookiePath(requestPath string) string {
	if requestPath == "" || requestPath[0] != '/' || requestPath == "/" {
		return "/"
	}
	lastSlash := strings.LastIndex(requestPath, "/")
	if lastSlash <= 0 {
		return "/"
	}
	return requestPath[:lastSlash]
}
