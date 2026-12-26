package sap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"howett.net/plist"
)

const defaultSAPUserAgent = "Configurator/2.18 (Macintosh; OS X 15.2; 24C101) AppleWebKit/0621.1.15.11.10"

// ResolveUserAgent selects an explicit User-Agent or synthesizes one matching the account OS version.
func ResolveUserAgent(userAgent, osVersion string) string {
	cleanUA := strings.TrimSpace(userAgent)
	if cleanUA != "" && !strings.ContainsAny(cleanUA, "\r\n\x00") {
		return cleanUA
	}
	cleanOS := strings.TrimSpace(osVersion)
	if cleanOS != "" && !strings.ContainsAny(cleanOS, "\r\n\x00;()") {
		build := "23G93"
		switch {
		case strings.HasPrefix(cleanOS, "26.") || cleanOS == "26" || strings.HasPrefix(cleanOS, "16.") || cleanOS == "16":
			build = "25A354"
		case strings.HasPrefix(cleanOS, "15.") || cleanOS == "15":
			build = "24C101"
		case strings.HasPrefix(cleanOS, "14.") || cleanOS == "14":
			build = "23G93"
		case strings.HasPrefix(cleanOS, "13.") || cleanOS == "13":
			build = "22G720"
		}
		return fmt.Sprintf("Configurator/2.18 (Macintosh; OS X %s; %s) AppleWebKit/0621.1.15.11.10", cleanOS, build)
	}
	return defaultSAPUserAgent
}

const (
	setupCertificateKey = "sign-sap-setup-cert"
	setupBufferKey      = "sign-sap-setup-buffer"
	maxSetupBody        = int64(1 << 20)
)

type setupProtocol struct {
	client    *http.Client
	userAgent string
	osVersion string
}

func (p setupProtocol) effectiveUserAgent() string {
	return ResolveUserAgent(p.userAgent, p.osVersion)
}

func (p setupProtocol) certificate(ctx context.Context, endpoint string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create SAP certificate request: %w", err)
	}

	request.Header.Set("User-Agent", p.effectiveUserAgent())

	body, err := p.send(request)
	if err != nil {
		return nil, fmt.Errorf("fetch SAP certificate: %w", err)
	}

	return plistBytes(body, setupCertificateKey)
}

func (p setupProtocol) exchange(ctx context.Context, endpoint string, input []byte) ([]byte, error) {
	envelope, err := plist.Marshal(map[string]any{setupBufferKey: input}, plist.XMLFormat)
	if err != nil {
		return nil, fmt.Errorf("encode SAP setup message: %w", err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(envelope))
	if err != nil {
		return nil, fmt.Errorf("create SAP setup request: %w", err)
	}

	request.Header.Set("Content-Type", "application/x-plist")
	request.Header.Set("User-Agent", p.effectiveUserAgent())

	body, err := p.send(request)
	if err != nil {
		return nil, fmt.Errorf("exchange SAP setup message: %w", err)
	}

	return plistBytes(body, setupBufferKey)
}

func (p setupProtocol) send(request *http.Request) ([]byte, error) {
	if p.client == nil {
		return nil, errors.New("SAP HTTP client is nil")
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("send SAP request: %w", err)
	}

	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxSetupBody))

		return nil, fmt.Errorf("apple returned %s", response.Status)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxSetupBody+1))
	if err != nil {
		return nil, fmt.Errorf("read SAP response: %w", err)
	}

	if int64(len(body)) > maxSetupBody {
		return nil, fmt.Errorf("apple response exceeds %d bytes", maxSetupBody)
	}

	return body, nil
}

func plistBytes(document []byte, key string) ([]byte, error) {
	var values map[string]any
	if _, err := plist.Unmarshal(document, &values); err != nil {
		return nil, fmt.Errorf("decode Apple plist: %w", err)
	}

	value, ok := values[key].([]byte)
	if !ok || len(value) == 0 {
		return nil, errors.New("Apple plist is missing " + key)
	}

	return value, nil
}
