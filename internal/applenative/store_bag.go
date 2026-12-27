package applenative

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

var storeBagAgent = personaStoreUserAgent(domain.DevicePersona{}, storeConfiguratorProduct)

type StoreSAPBag struct {
	AuthEndpoint   string
	SetupURL       string
	CertificateURL string
	Version        uint32
}

func validStoreSAPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Port() != "" && u.Port() != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "apple.com" || strings.HasSuffix(host, ".apple.com") || host == "mzstatic.com" || strings.HasSuffix(host, ".mzstatic.com")
}

// LoadStoreSAPBag reads the SAP tuple through the Store's existing transport and jar.
func LoadStoreSAPBag(ctx context.Context, httpClient *http.Client, guid string) (StoreSAPBag, error) {
	return loadStoreSAPBag(ctx, httpClient, guid, nil)
}

func loadStoreSAPBag(ctx context.Context, httpClient *http.Client, guid string, capture func(*url.URL, http.Header)) (StoreSAPBag, error) {
	return loadStoreSAPBagWithPersona(ctx, httpClient, guid, capture, domain.DevicePersona{})
}

func loadStoreSAPBagWithPersona(ctx context.Context, httpClient *http.Client, guid string, capture func(*url.URL, http.Header), persona domain.DevicePersona) (StoreSAPBag, error) {
	fail := func(status int, header http.Header, err error) (StoreSAPBag, error) {
		return StoreSAPBag{}, &StoreUpstreamError{Stage: "auth_bag", HTTPStatus: status, OriginatingSystem: storeOriginatingSystem(header), Err: err}
	}
	if httpClient == nil || !validStoreGUID(guid) {
		return fail(0, nil, ErrInvalidCredentials)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://init.itunes.apple.com/bag.xml?"+url.Values{"ix": {"6"}, "guid": {guid}}.Encode(), nil)
	if err != nil {
		return fail(0, nil, ErrStoreRejected)
	}
	applyPersonaRouteHeaders(req, persona.Route)
	applyStoreConfiguratorHeaders(req, persona)
	req.Header.Set("Accept", "application/xml, text/xml, */*")
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	raw, header, status, err := plusRead(&client, req)
	defer clear(raw)
	if capture != nil {
		capture(req.URL, header)
	}
	if status == http.StatusTooManyRequests || header.Get("Retry-After") != "" {
		return fail(status, header, retryError(ErrRateLimited, header))
	}
	if err != nil {
		return fail(status, header, err)
	}
	if status != http.StatusOK {
		return fail(status, header, ErrStoreRejected)
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(raw, &doc); err != nil || doc == nil {
		return fail(status, header, ErrStoreRejected)
	}
	readURL := func(key, fallback string) (string, bool) {
		value := doc[key]
		if value == nil || value == "" {
			value = doc[fallback]
		}
		text, ok := value.(string)
		return text, ok && validStoreSAPURL(text)
	}
	setup, setupOK := readURL("sign-sap-setup", "loc-sign-sap-setup")
	cert, certOK := readURL("sign-sap-setup-cert", "loc-sign-sap-setup-cert")
	auth, authPresent := doc["authenticateAccount"]
	if auth == nil || auth == "" {
		localized, present := doc["loc-authenticateAccount"]
		authPresent = authPresent || present
		auth = localized
	}
	if !authPresent {
		auth = storeLoginURL
	}
	authEndpoint, authString := auth.(string)
	version := doc["sign-sap-version"]
	if version == nil || version == "" {
		version = doc["loc-sign-sap-version"]
	}
	versionOK := version == nil || version == "" || version == "200" || version == uint64(200) || version == int64(200)
	if !setupOK || !certOK || !versionOK || !authString || !validStoreAuthURL(authEndpoint) {
		return fail(status, header, ErrStoreRejected)
	}
	return StoreSAPBag{AuthEndpoint: normalizeStoreAuthEndpoint(authEndpoint), SetupURL: setup, CertificateURL: cert, Version: 200}, nil
}
