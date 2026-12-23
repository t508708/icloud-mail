package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"howett.net/plist"
)

const authKitTeardown = "https://gsas.apple.com/grandslam/GsService2/teardown"
const TokenHeartbeat = "com.apple.gs.idms.hb"

func (c *GSAClient) RespondToSignIn(ctx context.Context, adsid, heartbeat, txn string, approve bool) error {
	if adsid == "" || heartbeat == "" || txn == "" || len(txn) > 512 {
		return ErrUpstreamService
	}
	anisette, err := c.Headers(ctx)
	if err != nil {
		return err
	}
	action := "albtn"
	if approve {
		action = "defbtn"
	}
	body, err := plist.Marshal(map[string]any{
		"Header":  map[string]any{},
		"Request": map[string]any{"action": action, "cmd": 100, "txnid": txn, "prkgen": false},
	}, plist.XMLFormat)
	if err != nil {
		return ErrUpstreamService
	}
	defer clear(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, authKitTeardown, bytes.NewReader(body))
	if err != nil {
		return ErrUpstreamService
	}
	req.Close = true
	req.GetBody = nil
	c.applyAuthKitDeviceHeaders(req, anisette)
	req.Header.Set("Content-Type", "text/x-xml-plist")
	req.Header.Set("Accept", "*/*")
	req.Header.Set("X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":"+heartbeat)))
	req.Header.Set("X-Apple-I-UrlSwitch-Info", base64.StdEncoding.EncodeToString([]byte(adsid+":teardown")))
	for _, header := range []string{"X-Apple-I-Device-Configuration-Mode", "X-Apple-I-DeviceUserMode"} {
		req.Header.Set(header, "0")
	}
	route := ResolveServiceRoute(anisette)
	req.Header.Set("X-Apple-Requested-Partition", route.Partition)
	if offset := lookupFamilyHeader(anisette, "X-Apple-I-TimeZone-Offset"); offset != "" {
		req.Header.Set("X-Apple-I-TimeZone-Offset", offset)
	} else if offset := routeTimezoneOffset(route, time.Now()); offset != "" {
		req.Header.Set("X-Apple-I-TimeZone-Offset", offset)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", 0, nil, "", "network_error", ErrUpstreamService)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrNativeSessionExpired
	case http.StatusTooManyRequests:
		return retryError(ErrRateLimited, resp.Header)
	}
	if resp.StatusCode/100 != 2 {
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, strconv.Itoa(resp.StatusCode), "http_status_error", ErrUpstreamService)
	}
	response, err := io.ReadAll(io.LimitReader(resp.Body, maxFamilyReplyBytes+1))
	if err != nil || len(response) > maxFamilyReplyBytes {
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, "", "read_error", ErrUpstreamService)
	}
	defer clear(response)
	if len(bytes.TrimSpace(response)) == 0 {
		return nil
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(response, &doc); err != nil || doc == nil {
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, "", "invalid_plist_body", ErrUpstreamService)
	}
	if inner, present := doc["Response"]; present {
		doc = familyObject(inner)
		if doc == nil {
			return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, "", "missing_response", ErrUpstreamService)
		}
	}
	wrapTeardownStatus := func() error {
		statusDoc, err := gsaStatus(doc)
		if err == nil {
			return nil
		}
		var diagnostic *GSAAuthError
		if errors.As(err, &diagnostic) {
			return err
		}
		ec := ""
		if statusDoc != nil {
			ec = strconv.FormatInt(familyInt(statusDoc["ec"]), 10)
		}
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, ec, "plist_status_error", err)
	}
	if _, present := doc["Status"]; present {
		return wrapTeardownStatus()
	}
	if _, present := doc["ec"]; present {
		return wrapTeardownStatus()
	}
	if len(doc) != 0 {
		return newGSAProtocolError("aps_teardown", "", "/grandslam/GsService2/teardown", resp.StatusCode, resp.Header, "", "unrecognized_plist_body", ErrUpstreamService)
	}
	return nil
}
