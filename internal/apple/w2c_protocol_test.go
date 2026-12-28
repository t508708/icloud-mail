package apple

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestW2CWebMailEndpointAndDefaultUserAgent(t *testing.T) {
	got := webMailEndpoint("https://p68-mccgateway.icloud.com", "/mailws2/v1/geqs/query", "CID-1", "123456")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", got, err)
	}
	q := u.Query()
	if q.Get("clientBuildNumber") != defaultBuild || q.Get("clientBuildNumber") != "2646Build26" {
		t.Fatalf("clientBuildNumber = %q, want %q", q.Get("clientBuildNumber"), defaultBuild)
	}
	if q.Get("clientMasteringNumber") != defaultMastering || q.Get("clientMasteringNumber") != "2646Build26" {
		t.Fatalf("clientMasteringNumber = %q, want %q", q.Get("clientMasteringNumber"), defaultMastering)
	}
	if strings.Contains(got, "2622Build20") {
		t.Fatalf("webMailEndpoint still contains stale build number: %q", got)
	}
	if q.Get("clientIntent") != "fetchMailboxCountQuery" {
		t.Fatalf("clientIntent = %q, want fetchMailboxCountQuery", q.Get("clientIntent"))
	}

	if !strings.Contains(userAgent, "Version/18.6 Safari/605.1.15") {
		t.Fatalf("default userAgent = %q, want Version/18.6 Safari/605.1.15", userAgent)
	}
	if strings.Contains(userAgent, "18.3.1") {
		t.Fatalf("default userAgent still references stale 18.3.1: %q", userAgent)
	}
}

func TestW2CWebPaginationMarkerValueAware(t *testing.T) {
	benign := []struct {
		name string
		body string
	}{
		{"hasMore_false", `{"success":true,"result":{"hmeEmails":[],"hasMore":false}}`},
		{"has_more_null", `{"success":true,"result":{"hmeEmails":[],"has_more":null,"hasNext":false,"has_next":null}}`},
		{"empty_tokens", `{"success":true,"result":{"hmeEmails":[],"next":null,"cursor":"","continuationToken":"","next_token":null,"nextPage":[],"nextCursor":{}}}`},
		{"offset_zero_and_null", `{"success":true,"result":{"hmeEmails":[],"offset":0}}`},
		{"offset_null", `{"success":true,"result":{"hmeEmails":[],"offset":null}}`},
		{"page_zero_or_one", `{"success":true,"result":{"hmeEmails":[],"page":1}}`},
		{"page_zero", `{"success":true,"result":{"hmeEmails":[],"page":0}}`},
		{"page_null", `{"success":true,"result":{"hmeEmails":[],"page":null}}`},
		{"pagination_benign_object", `{"success":true,"result":{"hmeEmails":[],"pagination":{"hasMore":false,"page":1,"offset":0,"next":null,"pageSize":100}}}`},
		{"paging_false_and_empty", `{"success":true,"result":{"hmeEmails":[],"paging":false,"pagination":{}}}`},
		{"pagination_null", `{"success":true,"result":{"hmeEmails":[],"pagination":null}}`},
	}
	for _, tc := range benign {
		t.Run("benign_"+tc.name, func(t *testing.T) {
			if containsPaginationMarker([]byte(tc.body)) {
				t.Fatalf("containsPaginationMarker(%s) = true, want false", tc.body)
			}
		})
	}

	paginated := []struct {
		name string
		body string
	}{
		{"hasMore_true", `{"success":true,"result":{"hmeEmails":[],"hasMore":true}}`},
		{"hasMore_string", `{"success":true,"result":{"hmeEmails":[],"hasMore":"false"}}`},
		{"hasNext_number", `{"success":true,"result":{"hmeEmails":[],"has_next":1}}`},
		{"next_token", `{"success":true,"result":{"hmeEmails":[],"next":"tok-2"}}`},
		{"cursor_number", `{"success":true,"result":{"hmeEmails":[],"cursor":2}}`},
		{"nextPage_nonempty_array", `{"success":true,"result":{"hmeEmails":[],"nextPage":["p2"]}}`},
		{"nextCursor_nonempty_obj", `{"success":true,"result":{"hmeEmails":[],"nextCursor":{"id":"2"}}}`},
		{"offset_positive", `{"success":true,"result":{"hmeEmails":[],"offset":25}}`},
		{"offset_negative", `{"success":true,"result":{"hmeEmails":[],"offset":-1}}`},
		{"offset_string", `{"success":true,"result":{"hmeEmails":[],"offset":"0"}}`},
		{"page_two", `{"success":true,"result":{"hmeEmails":[],"page":2}}`},
		{"page_negative", `{"success":true,"result":{"hmeEmails":[],"page":-1}}`},
		{"page_string", `{"success":true,"result":{"hmeEmails":[],"page":"1"}}`},
		{"pagination_true", `{"success":true,"result":{"hmeEmails":[],"pagination":true}}`},
		{"pagination_string", `{"success":true,"result":{"hmeEmails":[],"pagination":"next"}}`},
		{"pagination_nested_hasMore_true", `{"success":true,"result":{"hmeEmails":[],"pagination":{"hasMore":true,"page":1}}}`},
		{"nested_paging_page_two", `{"success":true,"result":{"hmeEmails":[],"paging":{"hasMore":false,"page":2}}}`},
		{"nested_pagination_next", `{"success":true,"result":{"hmeEmails":[],"pagination":{"next":"cursor-2"}}}`},
		{"totalPages_two", `{"success":true,"result":{"hmeEmails":[],"pagination":{"page":1,"totalPages":2}}}`},
		{"total_pages_two", `{"success":true,"result":{"hmeEmails":[],"total_pages":2}}`},
		{"pageCount_two", `{"success":true,"result":{"hmeEmails":[],"pageCount":2}}`},
		{"pages_two", `{"success":true,"result":{"hmeEmails":[],"pages":2}}`},
		{"hasNextPage_true", `{"success":true,"result":{"hmeEmails":[],"hasNextPage":true}}`},
		{"has_next_page_true", `{"success":true,"result":{"hmeEmails":[],"has_next_page":true}}`},
		{"nextOffset_nonempty", `{"success":true,"result":{"hmeEmails":[],"nextOffset":25}}`},
		{"bookmark_nonempty", `{"success":true,"result":{"hmeEmails":[],"bookmark":"bm-2"}}`},
		{"startKey_nonempty", `{"success":true,"result":{"hmeEmails":[],"startKey":"sk-2"}}`},
		{"lastEvaluatedKey_nonempty", `{"success":true,"result":{"hmeEmails":[],"lastEvaluatedKey":{"id":"2"}}}`},
		{"page_float", `{"success":true,"result":{"hmeEmails":[],"page":1.5}}`},
		{"offset_float", `{"success":true,"result":{"hmeEmails":[],"offset":0.0}}`},
		{"limit_zero", `{"success":true,"result":{"hmeEmails":[],"limit":0}}`},
		{"pagination_unknown_nonempty_key", `{"success":true,"result":{"hmeEmails":[],"pagination":{"page":1,"remaining":5}}}`},
		{"paging_unknown_bool_key", `{"success":true,"result":{"hmeEmails":[],"paging":{"page":1,"moreAvailable":false}}}`},
	}
	for _, tc := range paginated {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			if !containsPaginationMarker([]byte(tc.body)) {
				t.Fatalf("containsPaginationMarker(%s) = false, want true", tc.body)
			}
		})
	}

	// Verify validateListCounts fail-closed page-limit truncation detection.
	limitRejects := []struct {
		name  string
		body  string
		count int
	}{
		{"hit_limit_no_completion", `{"success":true,"result":{"hmeEmails":[{}],"limit":1}}`, 1},
		{"hit_pageSize_no_completion", `{"success":true,"result":{"hmeEmails":[{},{}],"pagination":{"page":1,"pageSize":2}}}`, 2},
		{"pagination_count_mismatch", `{"success":true,"result":{"hmeEmails":[{}],"pagination":{"count":2,"hasMore":false}}}`, 1},
		{"nonempty_with_totalPages_zero", `{"success":true,"result":{"hmeEmails":[{}],"limit":1,"totalPages":0}}`, 1},
		{"nested_entry_hasMore_false_not_list_completion", `{"success":true,"result":{"hmeEmails":[{"hasMore":false}],"limit":1}}`, 1},
		{"unrelated_nested_object_hasMore_false_not_list_completion", `{"success":true,"result":{"hmeEmails":[{}],"limit":1,"meta":{"hasMore":false}}}`, 1},
	}
	for _, tc := range limitRejects {
		t.Run("limit_reject_"+tc.name, func(t *testing.T) {
			if err := validateListCounts([]byte(tc.body), tc.count); err == nil {
				t.Fatalf("validateListCounts(%s, %d) = nil, want error", tc.body, tc.count)
			}
		})
	}

	limitAllows := []struct {
		name  string
		body  string
		count int
	}{
		{"below_limit", `{"success":true,"result":{"hmeEmails":[{}],"limit":100}}`, 1},
		{"empty_with_totalPages_zero", `{"success":true,"result":{"hmeEmails":[],"limit":10,"totalPages":0}}`, 0},
		{"hit_limit_with_hasMore_false", `{"success":true,"result":{"hmeEmails":[{}],"limit":1,"hasMore":false}}`, 1},
		{"hit_limit_with_total_match", `{"success":true,"result":{"hmeEmails":[{}],"limit":1,"total":1}}`, 1},
		{"hit_limit_with_totalPages_one", `{"success":true,"result":{"hmeEmails":[{}],"pagination":{"page":1,"pageSize":1,"totalPages":1}}}`, 1},
	}
	for _, tc := range limitAllows {
		t.Run("limit_allow_"+tc.name, func(t *testing.T) {
			if err := validateListCounts([]byte(tc.body), tc.count); err != nil {
				t.Fatalf("validateListCounts(%s, %d) unexpected err = %v", tc.body, tc.count, err)
			}
		})
	}
}

func TestW2CLoginRepairURLQueryFlexAndSecurity(t *testing.T) {
	makeResp := func(location string) responseData {
		h := make(http.Header)
		h.Set("scnt", "scnt-1")
		h.Set("X-Apple-ID-Session-Id", "sess-1")
		h.Set("X-Apple-Repair-Session-Token", "rep-1")
		h.Set("X-Apple-OAuth-Context", "oauth-1")
		h.Set("Location", location)
		return responseData{status: http.StatusPreconditionFailed, header: h}
	}

	allowed := []string{
		"https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&language=en_US&v=0.3.4",
		"https://account.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&clientId=cid-123&authVersion=2&state=opaque_state-1.0",
		"https://account.apple.com.cn/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&flow.id=repair_v2&trace-id=abc#step1",
	}
	for _, raw := range allowed {
		resp := makeResp(raw)
		u, ok := loginRepairLocation(resp, defaultWidgetKey)
		if !ok || u == nil {
			t.Fatalf("expected repair location %q to be accepted, diag=%s", raw, loginRepairDiagnostic(resp, defaultWidgetKey))
		}
		if diag := loginRepairDiagnostic(resp, defaultWidgetKey); !strings.Contains(diag, "location=accepted") {
			t.Fatalf("expected location=accepted in diagnostic for %q, got %q", raw, diag)
		}
	}

	rejected := []struct {
		name string
		url  string
	}{
		{"http_scheme", "http://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3"},
		{"userinfo", "https://user:pass@appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3"},
		{"disallowed_host", "https://evil.example.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3"},
		{"wrong_path", "https://appleid.apple.com/widget/account/other?widgetKey=" + defaultWidgetKey + "&rv=3"},
		{"wrong_rv", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=11"},
		{"duplicate_rv", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&rv=11"},
		{"case_override_rv", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&RV=99"},
		{"case_override_widgetKey", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&widgetkey=evil"},
		{"mismatched_duplicate_widgetKey", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&widgetKey=evil&rv=3"},
		{"empty_query_key", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&=foo"},
		{"invalid_char_key", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&bad/key=1"},
		{"overlong_key", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&" + strings.Repeat("a", 65) + "=1"},
		{"control_char_value", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&state=ok%0d%0aX-Injected:1"},
		{"redirect_uri_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&redirect_uri=https://evil.example.com"},
		{"returnUrl_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&returnUrl=https://evil.example.com"},
		{"next_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&next=/evil"},
		{"callback_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&callback=https://evil.example.com"},
		{"continue_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&continue=https://evil.example.com"},
		{"url_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&url=https://evil.example.com"},
		{"unknown_param", "https://appleid.apple.com/widget/account/repair?widgetKey=" + defaultWidgetKey + "&rv=3&unexpectedParam=1"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			resp := makeResp(tc.url)
			if u, ok := loginRepairLocation(resp, defaultWidgetKey); ok || u != nil {
				t.Fatalf("expected repair location %q to be rejected", tc.url)
			}
			if diag := loginRepairDiagnostic(resp, defaultWidgetKey); strings.Contains(diag, "location=accepted") {
				t.Fatalf("diagnostic must not report accepted for rejected url %q: %s", tc.url, diag)
			}
		})
	}
}

func TestW2CErrorServiceCodesClassification(t *testing.T) {
	cases := []struct {
		code         string
		wantCategory ServiceCodeCategory
		wantLocked   bool
		wantConflict bool
		wantNonRetry bool
	}{
		{"-20208", ServiceCodeAccountLocked, true, false, true},
		{"-20209", ServiceCodeAccountLocked, true, false, true},
		{"-20210", ServiceCodeAccountLocked, true, false, true},
		{"-20755", ServiceCodeAccountLocked, true, false, true},
		{"-20283", ServiceCodeSignInRestricted, false, false, true},
		{"-900007", ServiceCodeSessionConflict, false, true, true},
		{"-22420", ServiceCodeAuthRestricted, false, false, true},
		{"-22422", ServiceCodeAuthRestricted, false, false, true},
		{"-28043", ServiceCodeDeviceAttestation, false, false, true},
		{"-29004", ServiceCodeSignatureInvalid, false, false, true},
		{"2034", ServiceCodeStoreSessionInvalid, false, false, true},
		{"2002", ServiceCodeStoreSessionInvalid, false, false, true},
		{"-5001", ServiceCodeStoreSessionInvalid, false, false, true},
		{"-41015", ServiceCodeRateLimited, false, false, false},
		{"999999", ServiceCodeUnknown, false, false, false},
	}
	for _, tc := range cases {
		if got := ClassifyServiceCode(tc.code); got != tc.wantCategory {
			t.Errorf("ClassifyServiceCode(%q) = %q, want %q", tc.code, got, tc.wantCategory)
		}
		if got := IsAccountLockedServiceCode(tc.code); got != tc.wantLocked {
			t.Errorf("IsAccountLockedServiceCode(%q) = %v, want %v", tc.code, got, tc.wantLocked)
		}
		if got := IsSessionConflictServiceCode(tc.code); got != tc.wantConflict {
			t.Errorf("IsSessionConflictServiceCode(%q) = %v, want %v", tc.code, got, tc.wantConflict)
		}
		if got := IsNonRetryableServiceCode(tc.code); got != tc.wantNonRetry {
			t.Errorf("IsNonRetryableServiceCode(%q) = %v, want %v", tc.code, got, tc.wantNonRetry)
		}
	}

	lockedResp := responseData{
		status: http.StatusForbidden,
		header: make(http.Header),
		body:   []byte(`{"serviceErrors":[{"code":"-20208"}]}`),
	}
	lockedErr := lockedResp.operationError("sign in", ErrAuthentication, nil)
	if lockedErr.Kind != ErrAccountLocked || lockedErr.Retryable || lockedErr.ServiceCode != "-20208" {
		t.Fatalf("unexpected -20208 error: %+v", lockedErr)
	}

	conflictResp := responseData{
		status: http.StatusInternalServerError,
		header: make(http.Header),
		body:   []byte(`{"serviceErrors":[{"code":"-900007"}]}`),
	}
	conflictErr := conflictResp.operationError("sign in", ErrService, nil)
	if conflictErr.Retryable || conflictErr.ServiceCode != "-900007" {
		t.Fatalf("unexpected -900007 error (must not be retryable): %+v", conflictErr)
	}
}

func TestPkgB_WebMailEndpointUsesDynamicClientBuildAndMastering(t *testing.T) {
	got := webMailEndpointWithBuild("https://p68-mccgateway.icloud.com", "/mailws2/v1/thread/search", "CID-9", "999001", "2701Build99", "2701Build88")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", got, err)
	}
	if u.Query().Get("clientBuildNumber") != "2701Build99" {
		t.Fatalf("clientBuildNumber=%q want 2701Build99", u.Query().Get("clientBuildNumber"))
	}
	if u.Query().Get("clientMasteringNumber") != "2701Build88" {
		t.Fatalf("clientMasteringNumber=%q want 2701Build88", u.Query().Get("clientMasteringNumber"))
	}

	var seenBuilds, seenMasterings []string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seenBuilds = append(seenBuilds, req.URL.Query().Get("clientBuildNumber"))
		seenMasterings = append(seenMasterings, req.URL.Query().Get("clientMasteringNumber"))
		body := `{"domainObjects":[{"identifier":"folder-inbox","name":"INBOX","uidValidity":42}]}`
		if strings.Contains(req.URL.Path, "/thread/search") {
			body = `{"threadList":[]}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})
	client, err := NewClient(Config{
		Transport:             rt,
		ClientBuildNumber:     "2710Build11",
		ClientMasteringNumber: "2710Build12",
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	sess := Session{
		Region:         RegionGlobal,
		DSID:           "999001",
		ClientID:       "CID-9",
		MailGatewayURL: "https://p68-mccgateway.icloud.com",
		Cookies: []PersistentCookie{
			{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "tok", Domain: ".icloud.com", Path: "/"},
		},
	}
	if _, _, err := client.readMailboxMail(context.Background(), sess, WebMailReadOptions{HeadOnly: true}); err != nil {
		t.Fatalf("readMailboxMail: %v", err)
	}
	if len(seenBuilds) < 2 {
		t.Fatalf("expected at least 2 webmail requests (geqs + search), got %d", len(seenBuilds))
	}
	for i := range seenBuilds {
		if seenBuilds[i] != "2710Build11" || seenMasterings[i] != "2710Build12" {
			t.Fatalf("request %d build=%q mastering=%q, want 2710Build11 / 2710Build12", i, seenBuilds[i], seenMasterings[i])
		}
	}
}
