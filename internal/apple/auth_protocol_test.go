package apple

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDecodeHME_421AndBodyAuthFailures(t *testing.T) {
	cases := []struct {
		name     string
		response responseData
		wantErr  error
	}{
		{
			name:     "http 421",
			response: responseData{status: http.StatusMisdirectedRequest},
			wantErr:  ErrInvalidSession,
		},
		{
			name:     "200 success false code 401",
			response: responseData{status: http.StatusOK, body: []byte(`{"success":false,"error":{"errorCode":"401"}}`)},
			wantErr:  ErrInvalidSession,
		},
		{
			name:     "200 success false code 403",
			response: responseData{status: http.StatusOK, body: []byte(`{"success":false,"errorCode":403}`)},
			wantErr:  ErrInvalidSession,
		},
		{
			name:     "200 success false code 421",
			response: responseData{status: http.StatusOK, body: []byte(`{"success":false,"code":"421"}`)},
			wantErr:  ErrInvalidSession,
		},
		{
			name:     "200 success false UNAUTHORIZED",
			response: responseData{status: http.StatusOK, body: []byte(`{"success":false,"error":{"reason":"UNAUTHORIZED"}}`)},
			wantErr:  ErrInvalidSession,
		},
		{
			name:     "200 success false business error",
			response: responseData{status: http.StatusOK, body: []byte(`{"success":false,"error":{"errorCode":"-41015"}}`)},
			wantErr:  ErrService,
		},
	}
	for _, tc := range cases {
		t.Run("result/"+tc.name, func(t *testing.T) {
			_, err := decodeHMEResult("op", tc.response)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
		t.Run("mutation/"+tc.name, func(t *testing.T) {
			err := decodeHMEMutation("op", tc.response)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestAccountCall_421MapsToInvalidSession(t *testing.T) {
	c, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusMisdirectedRequest,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, err = c.accountCall(context.Background(), &AccountSession{}, http.MethodGet, "https://appleid.apple.com/account/manage", nil, make(http.Header), false)
	if !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("expected ErrInvalidSession on HTTP 421, got %v", err)
	}
}
