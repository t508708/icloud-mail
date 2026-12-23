package applenative

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/netproxy"
)

type fakeFactoryRT struct {
	id         int
	singleMade atomic.Int32
	h1Made     atomic.Int32
	returnNil  bool
	fn         func(*http.Request) (*http.Response, error)
}

func (f *fakeFactoryRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.fn != nil {
		return f.fn(req)
	}
	return nil, errors.New("unexpected roundtrip")
}

func (f *fakeFactoryRT) NewSingleUseTransport() http.RoundTripper {
	f.singleMade.Add(1)
	if f.returnNil {
		return nil
	}
	return &fakeFactoryRT{id: f.id + 100, fn: f.fn}
}

func (f *fakeFactoryRT) NewHTTP1Transport() http.RoundTripper {
	f.h1Made.Add(1)
	if f.returnNil {
		return nil
	}
	return &fakeFactoryRT{id: f.id + 200, fn: f.fn}
}

type testWrapper struct {
	base http.RoundTripper
}

func (w testWrapper) RoundTrip(req *http.Request) (*http.Response, error) { return w.base.RoundTrip(req) }
func (w testWrapper) UnwrapTransport() http.RoundTripper                { return w.base }
func (w testWrapper) WithBaseTransport(b http.RoundTripper) http.RoundTripper {
	return testWrapper{base: b}
}

type opaqueFailRT struct{ err error }

func (o opaqueFailRT) RoundTrip(*http.Request) (*http.Response, error) { return nil, o.err }

func TestForceHTTP1Transport_DelegatesSingleUseAndHTTP1Factory(t *testing.T) {
	inner := &fakeFactoryRT{id: 1}
	wrapped := testWrapper{base: inner}

	single := ForceHTTP1Transport(wrapped, true).(testWrapper)
	if inner.singleMade.Load() != 1 || single.base.(*fakeFactoryRT).id != 101 {
		t.Fatalf("expected single-use delegation, calls=%d got=%#v", inner.singleMade.Load(), single.base)
	}

	h1 := ForceHTTP1Transport(wrapped, false).(testWrapper)
	if inner.h1Made.Load() != 1 || h1.base.(*fakeFactoryRT).id != 201 {
		t.Fatalf("expected http1 delegation, calls=%d got=%#v", inner.h1Made.Load(), h1.base)
	}
}

func TestChangeNCSub_SingleUseIsolationAndOpaqueFallback(t *testing.T) {
	t.Run("real_utls_single_use_preserves_pre_write_cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		appleRT := netproxy.WrapAppleTransport(&http.Transport{DisableCompression: true}, func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dial should not run on canceled context")
			return nil, nil
		})
		sc := NewStoreClient(appleRT, 5*time.Second)
		defer sc.Close()
		id := testStoreIdentity()
		err := sc.changeNCSub(ctx, id, "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub?quota=6449562876", "6449562876")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled before write, got %v", err)
		}
	})

	t.Run("factory_returning_nil_or_opaque_enters_unconfirmed", func(t *testing.T) {
		nilFactory := &fakeFactoryRT{returnNil: true, fn: func(*http.Request) (*http.Response, error) {
			return nil, errors.New("dial boom")
		}}
		sc := NewStoreClient(nilFactory, 5*time.Second)
		defer sc.Close()
		id := testStoreIdentity()
		err := sc.changeNCSub(t.Context(), id, "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub?quota=6449562876", "6449562876")
		if !errors.Is(err, ErrPurchaseUnconfirmed) {
			t.Fatalf("expected ErrPurchaseUnconfirmed for nil single-use factory, got %v", err)
		}

		scOpaque := NewStoreClient(testWrapper{base: opaqueFailRT{err: errors.New("opaque boom")}}, 5*time.Second)
		defer scOpaque.Close()
		err = scOpaque.changeNCSub(t.Context(), id, "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub?quota=6449562876", "6449562876")
		if !errors.Is(err, ErrPurchaseUnconfirmed) {
			t.Fatalf("expected ErrPurchaseUnconfirmed for opaque wrapper, got %v", err)
		}
	})
}

func newLocalStoreTLSServer(t *testing.T, handler http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Store UTLS Test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "buy.itunes.apple.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"buy.itunes.apple.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
		NextProtos:   []string{"h2", "http/1.1"},
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

func TestStoreClient_PurchaseTracingPreservesSignatureCookiesAndUnconfirmedOnPostConnDrop(t *testing.T) {
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	var seenSig string
	var seenBody string
	var seenProto string
	var dropAfterConnect atomic.Bool

	srv, pool := newLocalStoreTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dropAfterConnect.Load() {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("expected http.Hijacker on HTTP/1.1")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		seenProto = r.Proto
		seenSig = r.Header.Get("X-Apple-ActionSignature")
		raw, _ := io.ReadAll(r.Body)
		seenBody = string(raw)
		w.Header().Add("Set-Cookie", "itspod=42; Path=/; Secure")
		w.Header().Add("Set-Cookie", "mz_at0=tok123; Path=/; Secure")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jingleDocType":"purchaseSuccess"}`))
	}))

	base := NewStoreHTTPTransport(&http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	})
	rt := netproxy.WrapAppleTransportHTTP1Only(base, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, srv.Listener.Addr().String())
	})
	sc := NewStoreClient(rt, 5*time.Second)
	sc.PurchaseWriteTracing = true
	defer sc.Close()

	id := testStoreIdentity()
	wantBody := "<plist><dict><key>k</key><string>v</string></dict></plist>"
	wantSig := "MDEyMzQ1Njc4OWFiY2RlZg=="
	extra := http.Header{}
	extra.Set("X-Apple-ActionSignature", wantSig)

	respBody, err := sc.commerceRequestWithHeaders(t.Context(), id, http.MethodPost, "https://buy.itunes.apple.com"+storeBuyPath, "application/x-apple-plist", []byte(wantBody), extra)
	if err != nil {
		t.Fatalf("purchase request failed: %v", err)
	}
	if seenProto != "HTTP/1.1" || seenSig != wantSig || seenBody != wantBody {
		t.Fatalf("proto=%q sig=%q body=%q", seenProto, seenSig, seenBody)
	}
	if string(respBody) != `{"jingleDocType":"purchaseSuccess"}` {
		t.Fatalf("unexpected body: %q", string(respBody))
	}

	// Verify multi-value Set-Cookie preservation through uTLS HTTP/1.1 transport.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://buy.itunes.apple.com"+storeBuyPath, http.NoBody)
	_, hdr, status, err := storeRead(sc.http, req)
	if err != nil || status != http.StatusOK {
		t.Fatalf("storeRead failed: status=%d err=%v", status, err)
	}
	if cookies := hdr.Values("Set-Cookie"); len(cookies) != 2 {
		t.Fatalf("expected 2 Set-Cookie values preserved, got %v", cookies)
	}

	// Post-connect drop during purchase must enter reconciliation (ErrPurchaseUnconfirmed).
	dropAfterConnect.Store(true)
	_, err = sc.commerceRequestWithHeaders(t.Context(), id, http.MethodPost, "https://buy.itunes.apple.com"+storeBuyPath, "application/x-apple-plist", []byte(wantBody), extra)
	if !errors.Is(err, ErrPurchaseUnconfirmed) {
		t.Fatalf("expected ErrPurchaseUnconfirmed on post-connect drop, got %v", err)
	}

	// Dial-phase failure (before GotConn/WroteHeaders) must preserve cancellation error.
	dialCtx, cancelDial := context.WithCancel(t.Context())
	defer cancelDial()
	dialCanceledRT := netproxy.WrapAppleTransportHTTP1Only(base, func(context.Context, string, string) (net.Conn, error) {
		cancelDial()
		return nil, context.Canceled
	})
	scCancel := NewStoreClient(dialCanceledRT, 5*time.Second)
	scCancel.PurchaseWriteTracing = true
	defer scCancel.Close()
	_, err = scCancel.commerceRequestWithHeaders(dialCtx, id, http.MethodPost, "https://buy.itunes.apple.com"+storeBuyPath, "application/x-apple-plist", []byte(wantBody), extra)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-connect dial error, got %v", err)
	}
}
