package applenative

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type familyTestTransport struct {
	server *httptest.Server
	base   http.RoundTripper
}

func (t familyTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := url.Parse(t.server.URL)
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = target.Scheme
	clone.URL.Host = target.Host
	clone.Host = req.URL.Host
	return t.base.RoundTrip(clone)
}

func newFamilyTestClient(t *testing.T, handler http.HandlerFunc) *FamilyClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := NewFamilyClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second)
	client.confirmWait = 5 * time.Second
	client.attemptTimeout = 2 * time.Second
	client.confirmSleep = -1
	return client
}

func familyTestCreds(appleID, dsid string) FamilyCredentials {
	return FamilyCredentials{
		AppleID:      appleID,
		DSID:         dsid,
		ADSID:        "001122-01-test-adsid",
		MMEAuthToken: "mme-token",
		ICloudToken:  "icloud-token",
		FamilyToken:  "family-token",
		DeviceID:     "DEVICE-UUID-1",
		AnisetteHeaders: map[string]string{
			"X-Apple-I-Country": "US",
			"X-Apple-I-Locale":  "en_US",
		},
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, status int, payload map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Fatalf("encode json: %v", err)
	}
}

func testURLBag() map[string]any {
	return map[string]any{
		"urls": map[string]any{
			"getFamilyDetails":       "https://setup.icloud.com/setup/family/getFamilyDetails",
			"checkFamilyEligibility": "https://setup.icloud.com/setup/family/checkFamilyEligibility",
			"removeFromFamily":       "https://setup.icloud.com/setup/family/removeFromFamily",
			"getFamilySubscriptions": "https://setup.icloud.com/setup/family/getFamilySubscriptions",
		},
	}
}

func testStoragePayload(participating, available, enabled bool) map[string]any {
	return map[string]any{
		"isParticipatingInFamilyStorage": participating,
		"familyStorageAvailable":         available,
		"isEnabled":                      enabled,
		"storageInBytes":                 int64(Bytes50GB),
	}
}

func TestRemoveFamilyMemberWithIdentity_MatchesByDSIDAndAlias(t *testing.T) {
	var (
		mu             sync.Mutex
		removed        atomic.Bool
		removeCalls    atomic.Int32
		capturedMethod string
		capturedQuery  string
		capturedCT     string
		capturedBody   string
	)
	orgCreds := familyTestCreds("org@example.com", "100001")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			members := []any{
				map[string]any{
					"member-dsid":             "100001",
					"member-apple-id":         "org@example.com",
					"member-is-organizer":     true,
					"is-me":                   true,
					"member-is-child-account": false,
				},
			}
			if !removed.Load() {
				members = append(members, map[string]any{
					"member-dsid":             "200002",
					"member-apple-id":         "member.alias@icloud.com",
					"member-is-organizer":     false,
					"is-me":                   false,
					"member-is-child-account": false,
				})
			}
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members":      members,
			})
		case "/setup/mac/family/removeFamilyMember":
			bodyBytes, _ := io.ReadAll(r.Body)
			mu.Lock()
			capturedMethod = r.Method
			capturedQuery = r.URL.RawQuery
			capturedCT = r.Header.Get("Content-Type")
			capturedBody = string(bodyBytes)
			mu.Unlock()
			removeCalls.Add(1)
			removed.Store(true)
			writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		case "/setup/family/v2/macos/storage":
			writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
		case "/setup/family/getFamilySubscriptions":
			writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	})

	// 场景 1：仅传入登录邮箱（与 @icloud.com 别名不同）但携带 DSID，应通过 DSID 精准匹配。
	snap, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "200002", "login-only@gmail.com")
	if err != nil {
		t.Fatalf("RemoveFamilyMemberWithIdentity by DSID failed: %v", err)
	}
	if !snap.Member || !snap.Organizer || snap.MembersCount != 1 {
		t.Fatalf("unexpected snapshot after remove: member=%v organizer=%v count=%d", snap.Member, snap.Organizer, snap.MembersCount)
	}
	if removeCalls.Load() != 1 {
		t.Fatalf("expected 1 removeFamilyMember call, got %d", removeCalls.Load())
	}
	mu.Lock()
	gotMethod, gotCT, gotQuery, gotBody := capturedMethod, capturedCT, capturedQuery, capturedBody
	mu.Unlock()
	if gotMethod != http.MethodPost {
		t.Fatalf("expected POST, got %s", gotMethod)
	}
	if !strings.HasPrefix(gotCT, "application/json") {
		t.Fatalf("expected application/json Content-Type, got %q", gotCT)
	}
	if gotQuery != "" {
		t.Fatalf("expected empty query string, got %q", gotQuery)
	}
	var reqJSON map[string]any
	if err := json.Unmarshal([]byte(gotBody), &reqJSON); err != nil {
		t.Fatalf("decode removeFamilyMember JSON body: %v (raw=%q)", err, gotBody)
	}
	if reqJSON["familyId"] != "fam-123" || reqJSON["dsid"] != "200002" {
		t.Fatalf("expected JSON {familyId: fam-123, dsid: 200002}, got %v", reqJSON)
	}

	// 场景 2：无 DSID 时通过多候选邮箱列表（含别名）匹配成功。
	removed.Store(false)
	removeCalls.Store(0)
	snap2, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "", "login-only@gmail.com", "member.alias@icloud.com")
	if err != nil {
		t.Fatalf("RemoveFamilyMemberWithIdentity by candidate alias failed: %v", err)
	}
	if snap2.MembersCount != 1 || removeCalls.Load() != 1 {
		t.Fatalf("expected count=1 and 1 call, got count=%d calls=%d", snap2.MembersCount, removeCalls.Load())
	}
}

func TestRemoveFamilyMemberWithIdentity_BlocksPreconditions(t *testing.T) {
	cases := []struct {
		name        string
		selfOrg     bool
		targetChild bool
		targetDSID  string
		targetEmail string
	}{
		{name: "non-organizer blocked", selfOrg: false, targetChild: false, targetDSID: "200002", targetEmail: "mem@example.com"},
		{name: "child member blocked", selfOrg: true, targetChild: true, targetDSID: "200002", targetEmail: "child@example.com"},
		{name: "self removal blocked", selfOrg: true, targetChild: false, targetDSID: "100001", targetEmail: "org@example.com"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var removeCalls atomic.Int32
			orgCreds := familyTestCreds("org@example.com", "100001")
			client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/configurations/init":
					writeJSON(t, w, http.StatusOK, testURLBag())
				case "/setup/family/getFamilyDetails":
					writeJSON(t, w, http.StatusOK, map[string]any{
						"is-member-of-family": true,
						"family-id":           "fam-123",
						"family-members": []any{
							map[string]any{
								"member-dsid":             "100001",
								"member-apple-id":         "org@example.com",
								"member-is-organizer":     tc.selfOrg,
								"is-me":                   true,
								"member-is-child-account": false,
							},
							map[string]any{
								"member-dsid":             "200002",
								"member-apple-id":         "mem@example.com",
								"member-is-organizer":     !tc.selfOrg,
								"is-me":                   false,
								"member-is-child-account": tc.targetChild,
							},
						},
					})
				case "/setup/mac/family/removeFamilyMember":
					removeCalls.Add(1)
					writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
				default:
					t.Fatalf("unexpected request path: %s", r.URL.Path)
				}
			})
			_, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, tc.targetDSID, tc.targetEmail)
			if !errors.Is(err, ErrFamilyPrecondition) {
				t.Fatalf("expected ErrFamilyPrecondition, got %v", err)
			}
			if removeCalls.Load() != 0 {
				t.Fatalf("removeFamilyMember must not be called, got %d", removeCalls.Load())
			}
		})
	}
}

func TestRemoveFamilyMemberWithIdentity_PreservesLeavingMemberIsNull(t *testing.T) {
	var removeCalls atomic.Int32
	orgCreds := familyTestCreds("org@example.com", "100001")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{
						"member-dsid":             "100001",
						"member-apple-id":         "org@example.com",
						"member-is-organizer":     true,
						"is-me":                   true,
						"member-is-child-account": false,
					},
					map[string]any{
						"member-dsid":             "200002",
						"member-apple-id":         "mem@example.com",
						"member-is-organizer":     false,
						"is-me":                   false,
						"member-is-child-account": false,
					},
				},
			})
		case "/setup/mac/family/removeFamilyMember":
			removeCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":         1,
				"status-message": "API Exception. Unable to remove member.",
			})
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	})

	_, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "200002", "mem@example.com")
	if removeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 removeFamilyMember call without retry, got %d", removeCalls.Load())
	}
	var famUp *FamilyUpstreamError
	if !errors.As(err, &famUp) || famUp == nil {
		t.Fatalf("expected FamilyUpstreamError, got %v", err)
	}
	if famUp.Operation != "removeFamilyMember" || famUp.HTTPStatus != http.StatusOK || famUp.StatusCode != 1 || famUp.RawStatus != "1" || famUp.StatusMessage != "API Exception. Unable to remove member." {
		t.Fatalf("unexpected FamilyUpstreamError: %+v", famUp)
	}
}

func TestLeaveFamily_MemberSuccess(t *testing.T) {
	var (
		left           atomic.Bool
		removeCalls    atomic.Int32
		capturedQuery  string
		capturedBody   string
		capturedCT     string
		capturedMethod string
	)
	memCreds := familyTestCreds("mem@example.com", "200002")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			if left.Load() {
				writeJSON(t, w, http.StatusOK, map[string]any{
					"is-member-of-family": false,
				})
				return
			}
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{
						"member-dsid":             "100001",
						"member-apple-id":         "org@example.com",
						"member-is-organizer":     true,
						"is-me":                   false,
						"member-is-child-account": false,
					},
					map[string]any{
						"member-dsid":             "200002",
						"member-apple-id":         "mem.alias@icloud.com",
						"member-is-organizer":     false,
						"is-me":                   true,
						"member-is-child-account": false,
					},
				},
			})
		case "/setup/mac/family/leaveFamily":
			bodyBytes, _ := io.ReadAll(r.Body)
			capturedMethod = r.Method
			capturedQuery = r.URL.RawQuery
			capturedCT = r.Header.Get("Content-Type")
			capturedBody = string(bodyBytes)
			removeCalls.Add(1)
			left.Store(true)
			writeJSON(t, w, http.StatusOK, map[string]any{"isMemberOfFamily": false, "status": 0})
		case "/setup/family/checkFamilyEligibility":
			writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	})

	snap, err := client.LeaveFamily(context.Background(), memCreds)
	if err != nil {
		t.Fatalf("LeaveFamily failed: %v", err)
	}
	if snap.Member || !snap.EligibilityKnown || !snap.Eligible {
		t.Fatalf("expected non-member eligible snapshot, got member=%v eligKnown=%v elig=%v", snap.Member, snap.EligibilityKnown, snap.Eligible)
	}
	if removeCalls.Load() != 1 {
		t.Fatalf("expected 1 leaveFamily call, got %d", removeCalls.Load())
	}
	if capturedMethod != http.MethodPost || !strings.HasPrefix(capturedCT, "application/json") {
		t.Fatalf("unexpected method=%s contentType=%q", capturedMethod, capturedCT)
	}
	if capturedQuery != "" {
		t.Fatalf("expected empty query string, got %q", capturedQuery)
	}
	var leaveJSON map[string]any
	if err := json.Unmarshal([]byte(capturedBody), &leaveJSON); err != nil {
		t.Fatalf("decode leaveFamily JSON body: %v (raw=%q)", err, capturedBody)
	}
	if leaveJSON["familyId"] != "fam-123" || len(leaveJSON) != 1 {
		t.Fatalf("expected JSON {familyId: fam-123}, got %v", leaveJSON)
	}
}

func TestLeaveFamily_BlocksOrganizerAndChild(t *testing.T) {
	cases := []struct {
		name      string
		organizer bool
		child     bool
	}{
		{name: "organizer cannot leave", organizer: true, child: false},
		{name: "child cannot leave", organizer: false, child: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var removeCalls atomic.Int32
			creds := familyTestCreds("self@example.com", "200002")
			client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/configurations/init":
					writeJSON(t, w, http.StatusOK, testURLBag())
				case "/setup/family/getFamilyDetails":
					writeJSON(t, w, http.StatusOK, map[string]any{
						"is-member-of-family": true,
						"family-id":           "fam-123",
						"family-members": []any{
							map[string]any{
								"member-dsid":             "100001",
								"member-apple-id":         "other@example.com",
								"member-is-organizer":     !tc.organizer,
								"is-me":                   false,
								"member-is-child-account": false,
							},
							map[string]any{
								"member-dsid":             "200002",
								"member-apple-id":         "self@example.com",
								"member-is-organizer":     tc.organizer,
								"is-me":                   true,
								"member-is-child-account": tc.child,
							},
						},
					})
				case "/setup/mac/family/leaveFamily":
					removeCalls.Add(1)
					writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
				default:
					t.Fatalf("unexpected request path: %s", r.URL.Path)
				}
			})
			_, err := client.LeaveFamily(context.Background(), creds)
			if !errors.Is(err, ErrFamilyPrecondition) {
				t.Fatalf("expected ErrFamilyPrecondition, got %v", err)
			}
			if removeCalls.Load() != 0 {
				t.Fatalf("leaveFamily must not be called, got %d", removeCalls.Load())
			}
		})
	}
}

func TestLeaveFamily_PreservesLeavingMemberIsNull(t *testing.T) {
	var removeCalls atomic.Int32
	memCreds := familyTestCreds("mem@example.com", "200002")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{
						"member-dsid":             "100001",
						"member-apple-id":         "org@example.com",
						"member-is-organizer":     true,
						"is-me":                   false,
						"member-is-child-account": false,
					},
					map[string]any{
						"member-dsid":             "200002",
						"member-apple-id":         "mem@example.com",
						"member-is-organizer":     false,
						"is-me":                   true,
						"member-is-child-account": false,
					},
				},
			})
		case "/setup/mac/family/leaveFamily":
			removeCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":         1,
				"status-message": "leaving member is null",
			})
		default:
			t.Fatalf("unexpected request path: %s", r.URL.Path)
		}
	})

	_, err := client.LeaveFamily(context.Background(), memCreds)
	if removeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 leaveFamily call without retry, got %d", removeCalls.Load())
	}
	var famUp *FamilyUpstreamError
	if !errors.As(err, &famUp) || famUp == nil {
		t.Fatalf("expected FamilyUpstreamError, got %v", err)
	}
	if famUp.Operation != "leaveFamily" || famUp.HTTPStatus != http.StatusOK || famUp.StatusCode != 1 || famUp.RawStatus != "1" || famUp.StatusMessage != "leaving member is null" {
		t.Fatalf("unexpected FamilyUpstreamError: %+v", famUp)
	}
}

func TestLeaveAndRemove_CNRoutesToICloudCN(t *testing.T) {
	var hosts []string
	var mu sync.Mutex
	var done atomic.Bool
	cnCreds := familyTestCreds("mem@example.com", "200002")
	cnCreds.AnisetteHeaders["X-Apple-I-Country"] = "CN"
	cnCreds.AnisetteHeaders["X-Apple-I-Locale"] = "zh_CN"
	cnCreds.AnisetteHeaders["X-Apple-Requested-Partition"] = "1"

	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			if done.Load() {
				writeJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
				return
			}
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-cn-1",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": false, "member-is-child-account": false},
					map[string]any{"member-dsid": "200002", "member-apple-id": "mem@example.com", "member-is-organizer": false, "is-me": true, "member-is-child-account": false},
				},
			})
		case "/setup/mac/family/leaveFamily":
			mu.Lock()
			hosts = append(hosts, r.Host)
			mu.Unlock()
			done.Store(true)
			writeJSON(t, w, http.StatusOK, map[string]any{"isMemberOfFamily": false, "status": 0})
		case "/setup/family/checkFamilyEligibility":
			writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	if _, err := client.LeaveFamily(context.Background(), cnCreds); err != nil {
		t.Fatalf("LeaveFamily CN failed: %v", err)
	}
	if len(hosts) != 1 || hosts[0] != "setup.icloud.com.cn" {
		t.Fatalf("expected CN host setup.icloud.com.cn, got %v", hosts)
	}
}

func TestLeaveFamily_SucceedsWhenDetailsUnreadableOrStaleAfterConfirmedWrite(t *testing.T) {
	cases := []struct {
		name          string
		afterMode     string
		wantUnconfirm bool
	}{
		{name: "unreadable empty body after leave", afterMode: "empty", wantUnconfirm: false},
		{name: "stale cached roster after leave returns unconfirmed", afterMode: "stale", wantUnconfirm: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var left atomic.Bool
			memCreds := familyTestCreds("mem@example.com", "200002")
			client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/configurations/init":
					writeJSON(t, w, http.StatusOK, testURLBag())
				case "/setup/family/getFamilyDetails":
					if left.Load() && tc.afterMode == "empty" {
						w.WriteHeader(http.StatusOK)
						return
					}
					writeJSON(t, w, http.StatusOK, map[string]any{
						"is-member-of-family": true,
						"family-id":           "fam-123",
						"family-members": []any{
							map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": false, "member-is-child-account": false},
							map[string]any{"member-dsid": "200002", "member-apple-id": "mem@example.com", "member-is-organizer": false, "is-me": true, "member-is-child-account": false},
						},
					})
				case "/setup/mac/family/leaveFamily":
					left.Store(true)
					writeJSON(t, w, http.StatusOK, map[string]any{"isMemberOfFamily": false, "status": 0})
				case "/setup/family/checkFamilyEligibility":
					writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
			})
			snap, err := client.LeaveFamily(context.Background(), memCreds)
			if tc.wantUnconfirm {
				if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
					t.Fatalf("LeaveFamily must return ErrFamilyWriteUnconfirmed when read still reports member, got snap=%+v err=%v", snap, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LeaveFamily should succeed when post-write getFamilyDetails confirms non-member via empty body, got err: %v", err)
			}
			if snap.Member || !snap.EligibilityKnown || !snap.Eligible {
				t.Fatalf("expected non-member eligible snapshot, got %+v", snap)
			}
		})
	}
}

func TestRemoveFamilyMember_FallsBackToWriteResponseWhenDetailsStale(t *testing.T) {
	orgCreds := familyTestCreds("org@example.com", "100001")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			// 持续返回旧的 2 人缓存，模拟 Apple 读节点短暂延迟。
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true, "member-is-child-account": false},
					map[string]any{"member-dsid": "200002", "member-apple-id": "mem@example.com", "member-is-organizer": false, "is-me": false, "member-is-child-account": false},
				},
			})
		case "/setup/mac/family/removeFamilyMember":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":           0,
				"isMemberOfFamily": true,
				"family":           map[string]any{"familyId": "fam-123", "organizer": "100001", "members": []any{"100001"}},
				"familyMembers": []any{
					map[string]any{"dsid": "100001", "appleId": "org@example.com", "fullName": "Org User", "ageClassification": "ADULT"},
				},
			})
		case "/setup/family/v2/macos/storage":
			writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
		case "/setup/family/getFamilySubscriptions":
			writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	snap, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "200002", "mem@example.com")
	if err != nil {
		t.Fatalf("RemoveFamilyMemberWithIdentity should succeed from authoritative write response, got err: %v", err)
	}
	if !snap.Member || !snap.Organizer || snap.MembersCount != 1 {
		t.Fatalf("expected 1 remaining organizer member, got %+v", snap)
	}
}

func TestFetchFamily_FetchesStorageAndSubscriptionsConcurrently(t *testing.T) {
	storageArrived := make(chan struct{})
	subsArrived := make(chan struct{})
	var bothInFlight atomic.Bool
	var inFlight atomic.Int32

	creds := familyTestCreds("org@example.com", "100001")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true, "member-is-child-account": false},
				},
			})
		case "/setup/family/v2/macos/storage":
			if inFlight.Add(1) >= 2 {
				bothInFlight.Store(true)
			}
			defer inFlight.Add(-1)
			close(storageArrived)
			select {
			case <-subsArrived:
			case <-time.After(1 * time.Second):
				t.Errorf("getFamilySubscriptions did not run concurrently with storage")
			}
			writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
		case "/setup/family/getFamilySubscriptions":
			if inFlight.Add(1) >= 2 {
				bothInFlight.Store(true)
			}
			defer inFlight.Add(-1)
			close(subsArrived)
			select {
			case <-storageArrived:
			case <-time.After(1 * time.Second):
				t.Errorf("storage did not run concurrently with getFamilySubscriptions")
			}
			writeJSON(t, w, http.StatusOK, map[string]any{
				"familySharedServices": []any{
					map[string]any{"name": "ICLOUD_STORAGE", "groupID": "1"},
				},
			})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})

	snap, err := client.FetchFamily(context.Background(), creds)
	if err != nil {
		t.Fatalf("FetchFamily failed: %v", err)
	}
	if !bothInFlight.Load() {
		t.Fatalf("expected storage and subscriptions to execute concurrently")
	}
	if !snap.StorageEnabled || !snap.StorageSharedService || !snap.StorageAvailable {
		t.Fatalf("unexpected merged storage snapshot: %+v", snap)
	}
}

func TestLeaveFamily_ConfirmedWriteRequiresReadConfirmation(t *testing.T) {
	cases := []struct {
		name     string
		writeRes map[string]any
	}{
		{
			name:     "explicit isMemberOfFamily=false still requires read confirmation",
			writeRes: map[string]any{"isMemberOfFamily": false},
		},
		{
			name:     "explicit status=0 still requires read confirmation",
			writeRes: map[string]any{"status": 0},
		},
		{
			name:     "empty object still requires read confirmation",
			writeRes: map[string]any{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var detailHits atomic.Int32
			memCreds := familyTestCreds("mem@example.com", "200002")
			client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/configurations/init":
					writeJSON(t, w, http.StatusOK, testURLBag())
				case "/setup/family/getFamilyDetails":
					detailHits.Add(1)
					writeJSON(t, w, http.StatusOK, map[string]any{
						"is-member-of-family": true,
						"family-id":           "fam-123",
						"family-members": []any{
							map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": false, "member-is-child-account": false},
							map[string]any{"member-dsid": "200002", "member-apple-id": "mem@example.com", "member-is-organizer": false, "is-me": true, "member-is-child-account": false},
						},
					})
				case "/setup/mac/family/leaveFamily":
					writeJSON(t, w, http.StatusOK, tc.writeRes)
				case "/setup/family/checkFamilyEligibility":
					writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
			})
			_, err := client.LeaveFamily(context.Background(), memCreds)
			if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
				t.Fatalf("expected ErrFamilyWriteUnconfirmed when read-only roster remains bound, got %v", err)
			}
			// Initial readRosterWithDetails (1) + post-write confirmLeftFamily probes (4) = 5.
			if got := detailHits.Load(); got != 5 {
				t.Fatalf("expected 5 getFamilyDetails calls (1 pre-check + 4 post-write confirms), got %d", got)
			}
		})
	}
	if explicitLeaveResponseConfirmed(map[string]any{"isMemberOfFamily": true, "status": 0}) {
		t.Fatal("isMemberOfFamily=true must not be treated as confirmed leave")
	}
}

func TestRemoveFamilyMember_ConfirmedWriteWithMembersSkipsPolling(t *testing.T) {
	var detailHits atomic.Int32
	orgCreds := familyTestCreds("org@example.com", "100001")
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			detailHits.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-123",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true, "member-is-child-account": false},
					map[string]any{"member-dsid": "200002", "member-apple-id": "mem@example.com", "member-is-organizer": false, "is-me": false, "member-is-child-account": false},
				},
			})
		case "/setup/mac/family/removeFamilyMember":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":           0,
				"isMemberOfFamily": true,
				"family":           map[string]any{"familyId": "fam-123", "organizer": "100001", "members": []any{"100001"}},
				"familyMembers": []any{
					map[string]any{"dsid": "100001", "appleId": "org@example.com", "fullName": "Org User", "ageClassification": "ADULT"},
				},
			})
		case "/setup/family/v2/macos/storage":
			writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
		case "/setup/family/getFamilySubscriptions":
			writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	snap, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "200002", "mem@example.com")
	if err != nil {
		t.Fatalf("RemoveFamilyMemberWithIdentity failed: %v", err)
	}
	if !snap.Member || !snap.Organizer || snap.MembersCount != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if got := detailHits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 pre-write getFamilyDetails call with no polling, got %d", got)
	}
}
