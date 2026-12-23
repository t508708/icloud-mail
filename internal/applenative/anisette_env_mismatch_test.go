package applenative

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestAnisetteAlbertEnvMismatch(t *testing.T) {
	const mismatchPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Response</key>
	<dict>
		<key>Status</key>
		<dict>
			<key>ed</key>
			<string></string>
			<key>ec</key>
			<integer>-29003</integer>
			<key>em</key>
			<string>This action could not be completed due to possible environment mismatch.</string>
		</dict>
	</dict>
</dict>
</plist>`

	client, err := NewAnisetteClient("http://anisette.local:6969", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}, nil
	}), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Body:       io.NopCloser(bytes.NewBufferString(mismatchPlist)),
			Header:     http.Header{"Content-Type": []string{"text/x-xml-plist;charset=UTF-8"}},
		}, nil
	}), 5*time.Second)
	if err != nil {
		t.Fatalf("NewAnisetteClient failed: %v", err)
	}
	client.SetCachedClientInfo("<MacBookPro13,2> <Mac OS X;13.1;22C65> <com.apple.AuthKit/1 (com.apple.akd/1.0)>", "akd/1.0", time.Now().Add(time.Hour))

	dev := AnisetteDevice{Identifier: make([]byte, 16)}
	_, err = client.albert(context.Background(), "https://gsa.apple.com/grandslam/MidService/finishMachineProvisioning", dev, "dummy-cpim")
	if err == nil {
		t.Fatal("expected error for Apple -29003 environment mismatch")
	}
	if !errors.Is(err, ErrAnisetteEnvMismatch) {
		t.Fatalf("expected ErrAnisetteEnvMismatch, got: %v", err)
	}
	if !errors.Is(err, ErrAnisetteFailed) {
		t.Fatalf("expected ErrAnisetteFailed compatibility, got: %v", err)
	}
}
