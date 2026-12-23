package applenative

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type delegateReplyStub struct {
	status int
	data   []byte
	calls  int
	reads  int
	closes int
}

func (s *delegateReplyStub) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		req.Body.Close()
	}
	s.calls++
	return &http.Response{
		StatusCode: s.status,
		Header:     http.Header{"Content-Encoding": {"gzip"}, "Retry-After": {"120"}},
		Body:       s,
		Request:    req,
	}, nil
}

func (s *delegateReplyStub) Read(p []byte) (int, error) {
	s.reads++
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.data)
	s.data = s.data[n:]
	return n, nil
}

func (s *delegateReplyStub) Close() error {
	s.closes++
	return nil
}

func TestDelegateAndTermsRateLimitBeforeBody(t *testing.T) {
	for _, name := range []string{"legacy", "prefpane", "v2", "prepare", "accept"} {
		t.Run(name, func(t *testing.T) {
			stub := &delegateReplyStub{status: http.StatusTooManyRequests, data: []byte("bad gzip")}
			in := DelegateV2Input{Transport: stub, Email: "user@example.invalid", AltDSID: "1", PET: "stub"}
			terms := NativeAccountTermsInput{Transport: stub, AppleID: in.Email, ADSID: in.AltDSID, PET: in.PET}
			var err error
			switch name {
			case "legacy":
				_, err = LoginDelegates(t.Context(), stub, 0, nil, in.Email, in.AltDSID, in.PET)
			case "prefpane":
				_, err = LoginDelegatesPrefpane(t.Context(), in)
			case "v2":
				_, err = LoginDelegatesV2(t.Context(), in)
			case "prepare":
				_, err = PrepareNativeAccountTerms(t.Context(), terms)
			case "accept":
				plan := &NativeAccountTermsPlan{Origin: "https://setup.icloud.com"}
				_, err = AcceptNativeAccountTerms(t.Context(), plan, terms)
			}
			var retry *RetryError
			if !errors.Is(err, ErrRateLimited) || !errors.As(err, &retry) || retry.After != 120*time.Second {
				t.Fatalf("expected rate limit with 120s delay, got %#v", err)
			}
			if stub.calls != 1 || stub.reads != 0 || stub.closes != 1 {
				t.Fatalf("calls=%d reads=%d closes=%d", stub.calls, stub.reads, stub.closes)
			}
		})
	}
}

func TestDelegateGzipLimitAndTruncation(t *testing.T) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte("abcd")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := decodeBoundedGzip(buf.Bytes(), 4); err != nil || string(got) != "abcd" {
		t.Fatalf("at limit: %q, %v", got, err)
	}
	if got, err := decodeBoundedGzip(buf.Bytes(), 3); !errors.Is(err, ErrUpstreamService) || got != nil {
		t.Fatalf("over limit: %q, %v", got, err)
	}
	stub := &delegateReplyStub{status: http.StatusOK, data: buf.Bytes()[:buf.Len()-1]}
	_, err := LoginDelegates(t.Context(), stub, 0, nil, "user@example.invalid", "1", "stub")
	if !errors.Is(err, ErrUpstreamService) || !strings.Contains(err.Error(), "delegate_gzip_200") || stub.closes != 1 {
		t.Fatalf("truncated reply: err=%v closes=%d", err, stub.closes)
	}
}
