package applenative

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

type brokenNativeReply struct {
	status               int
	calls, reads, closes int
}

func (s *brokenNativeReply) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		req.Body.Close()
	}
	s.calls++
	return &http.Response{Request: req, StatusCode: s.status, Header: http.Header{"Retry-After": {"90"}}, Body: s}, nil
}

func (s *brokenNativeReply) Read([]byte) (int, error) {
	s.reads++
	return 0, io.ErrUnexpectedEOF
}

func (s *brokenNativeReply) Close() error {
	s.closes++
	return nil
}

func TestNativeRetryBeforeRead(t *testing.T) {
	for _, status := range []int{429, 503} {
		for _, path := range []string{"gsa", "family", "familyWrite", "auth", "commerce", "purchase", "bag", "landing", "redeem"} {
			t.Run(path+"/"+strconv.Itoa(status), func(t *testing.T) {
				reply := &brokenNativeReply{status: status}
				ctx := t.Context()
				id := testStoreIdentity()
				store := NewStoreClient(reply, time.Second)
				defer store.Close()
				want := ErrRateLimited
				var err error
				switch path {
				case "gsa":
					client := NewGSAClient(reply, time.Second, func(context.Context) (map[string]string, error) {
						return map[string]string{"X-Mme-Client-Info": "local"}, nil
					})
					defer client.Close()
					_, _, err = client.grandSlam(ctx, map[string]any{"o": "init"})
				case "family", "familyWrite":
					client := NewFamilyClient(reply, time.Second)
					defer client.Close()
					if path == "family" {
						_, err = client.request(ctx, http.MethodGet, "https://setup.icloud.com/bag", nil, FamilyCredentials{}, familyBag)
					} else {
						_, err = client.request(ctx, http.MethodPost, "https://setup.icloud.com/write", nil, FamilyCredentials{}, familyJSONMutation)
						if status == 503 {
							want = ErrFamilyWriteUnconfirmed
						}
					}
				case "auth":
					_, err = store.Authenticate(ctx, id.AppleID, id.GUID, []byte("dummy"), nil)
				case "commerce":
					_, err = store.commerceRequest(ctx, id, http.MethodGet, "https://buy.itunes.apple.com/read", "", nil)
				case "purchase":
					_, err = store.commerceRequest(ctx, id, http.MethodPost, "https://buy.itunes.apple.com"+storeBuyPath, "", []byte("a=1"))
					if status == 503 {
						want = ErrPurchaseUnconfirmed
					}
				case "bag", "landing":
					if path == "landing" {
						store.redeemLandingPage = "https://buy.itunes.apple.com/landing"
					}
					_, err = store.PrepareGiftCardRedeem(ctx, id)
				case "redeem":
					store.sapBag, store.sapBagGUID = &StoreSAPBag{}, id.GUID
					store.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
						return "MDEyMzQ1Njc4OWFiY2RlZg==", nil
					}
					result, submitErr := store.SubmitGiftCardRedeem(ctx, id, "https://buy.itunes.apple.com/redeem", "X123456789012345")
					if result.Outcome != "unknown" {
						t.Fatalf("outcome=%q err=%v", result.Outcome, submitErr)
					}
					err = submitErr
					if status == 503 {
						want = ErrStoreRedeemUnconfirmed
					}
				}
				var retry *RetryError
				if !errors.Is(err, want) || !errors.As(err, &retry) || retry.After != 90*time.Second {
					t.Errorf("want %v with 90s delay, got %v", want, err)
				}
				var gsaErr *GSAAuthError
				var familyErr *FamilyUpstreamError
				var storeErr *StoreUpstreamError
				if !(errors.As(err, &gsaErr) && gsaErr.HTTPStatus == status ||
					errors.As(err, &familyErr) && familyErr.HTTPStatus == status ||
					errors.As(err, &storeErr) && storeErr.HTTPStatus == status) {
					t.Errorf("missing HTTP status %d: %v", status, err)
				}
				if reply.calls != 1 || reply.reads != 0 || reply.closes != 1 {
					t.Errorf("calls=%d reads=%d closes=%d", reply.calls, reply.reads, reply.closes)
				}
			})
		}
	}
}

func TestAPSConnectClosesPartialDialOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	raw, peer := net.Pipe()
	defer raw.Close()
	defer peer.Close()
	calls := 0
	client := apsCourierClient{dial: func(context.Context, string, string) (net.Conn, error) {
		calls++
		cancel()
		return raw, context.Canceled
	}}
	if _, _, err := client.connect(ctx); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("dial socket not closed: %v", err)
	}
}

func TestNativeRetryCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, delay := range []time.Duration{0, time.Second} {
		if err := waitNativeRetry(ctx, delay); !errors.Is(err, context.Canceled) {
			t.Fatalf("delay %s: %v", delay, err)
		}
	}
}

func TestAPSHeartbeatCancelClosesConnection(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{apsServerName},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	raw, peer := net.Pipe()
	defer peer.Close()
	defer raw.Close()
	peer.SetDeadline(time.Now().Add(5 * time.Second))
	server := tls.Server(peer, &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		NextProtos:   []string{apsALPN},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := apsCourierClient{roots: roots, heartbeat: 250 * time.Millisecond,
		dial: func(context.Context, string, string) (net.Conn, error) { return raw, nil },
	}
	done := make(chan error, 1)
	go func() {
		done <- client.listen(ctx, &APSCredentials{cert, key}, make([]byte, 32),
			func([]byte) error { return nil }, func(APSNotice) {})
	}()
	if frame, err := readAPSFrame(server); err != nil || frame.command != apsConnect {
		t.Fatalf("connect: command=%d err=%v", frame.command, err)
	}
	if err := writeAPSFrame(server, apsFrame{apsConnectAck, []apsField{{1, []byte{0}}}}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []byte{apsWindow, apsFilter, apsKeepAlive} {
		if frame, err := readAPSFrame(server); err != nil || frame.command != cmd {
			t.Fatalf("want %d: command=%d err=%v", cmd, frame.command, err)
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("listen: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("heartbeat did not stop")
	}
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("connection not closed: %v", err)
	}
}

type countedNativeBody struct {
	left   int
	closed bool
}

func (b *countedNativeBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.EOF
	}
	n := min(len(p), b.left)
	b.left -= n
	return n, nil
}

func (b *countedNativeBody) Close() error {
	b.closed = true
	return nil
}

func TestNativeOversizedReply(t *testing.T) {
	const size = 16 << 20
	for _, path := range []string{"gsa", "family", "store"} {
		t.Run(path, func(t *testing.T) {
			body := &countedNativeBody{left: size}
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: body, Request: req, Header: make(http.Header)}, nil
			})
			var err error
			switch path {
			case "gsa":
				client := NewGSAClient(rt, time.Second, nil)
				defer client.Close()
				_, _, _, err = client.request(t.Context(), http.MethodGet, gsaPath, nil, nil)
			case "family":
				client := NewFamilyClient(rt, time.Second)
				defer client.Close()
				_, err = client.request(t.Context(), http.MethodGet, "https://setup.icloud.com/bag", nil, FamilyCredentials{}, familyBag)
			case "store":
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, storeLoginURL, nil)
				_, _, _, err = storeRead(&http.Client{Transport: rt}, req)
			}
			if err == nil || !body.closed || body.left == 0 || body.left == size {
				t.Fatalf("read=%d closed=%v err=%v", size-body.left, body.closed, err)
			}
		})
	}
}
