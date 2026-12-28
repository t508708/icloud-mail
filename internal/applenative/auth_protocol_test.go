package applenative

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

func testNativeSecrets() domain.NativeSessionSecrets {
	return domain.NativeSessionSecrets{
		DSID:         "100001",
		ADSID:        "001122-01-test-adsid",
		MMEAuthToken: "mme-token",
		ServiceDataURLs: map[string]string{
			"premiumMailSettingsURL": "https://p42-maildomainws.icloud.com/v1/hme",
			"accountSettingsURL":     "https://setup.icloud.com/setup/get_account_settings",
		},
	}
}

func testStoreIdentity() StoreIdentity {
	return StoreIdentity{
		AppleID:    "user@example.com",
		GUID:       "001122334455",
		StoreFront: "143441-1,29",
		Pod:        "42",
		Currency:   "USD",
		Secrets: domain.AppleStoreSecrets{
			DSID:          "100001",
			PasswordToken: "store-pw-token",
		},
	}
}

func TestFamilyAuthClassification_421And403(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		payload map[string]any
		wantErr error
	}{
		{
			name:    "421 maps to session expired",
			status:  http.StatusMisdirectedRequest,
			payload: map[string]any{"status": 421},
			wantErr: ErrNativeSessionExpired,
		},
		{
			name:    "403 empty body maps to session expired",
			status:  http.StatusForbidden,
			payload: nil,
			wantErr: ErrNativeSessionExpired,
		},
		{
			name:    "403 generic forbidden maps to session expired",
			status:  http.StatusForbidden,
			payload: map[string]any{"status": 403, "status-message": "session expired"},
			wantErr: ErrNativeSessionExpired,
		},
		{
			name:    "403 explicit business rejection stays unsupported auth",
			status:  http.StatusForbidden,
			payload: map[string]any{"status": 403, "status-message": "family is full"},
			wantErr: ErrFamilyUnsupportedAuth,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/configurations/init":
					writeJSON(t, w, http.StatusOK, testURLBag())
				case "/setup/family/getFamilyDetails":
					if tc.payload == nil {
						w.WriteHeader(tc.status)
						return
					}
					writeJSON(t, w, tc.status, tc.payload)
				default:
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
			})
			_, err := client.FetchFamily(context.Background(), familyTestCreds("org@example.com", "100001"))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestFamilyBagCache_InvalidateAndNewKeys(t *testing.T) {
	if !validCacheableFamilyBag(map[string]any{
		"getFamilyDetails":   "https://setup.icloud.com/setup/family/getFamilyDetails",
		"leaveFamily":        "https://setup.icloud.com/setup/mac/family/leaveFamily",
		"removeFamilyMember": "https://setup.icloud.com/setup/mac/family/removeFamilyMember",
	}) {
		t.Fatalf("expected validCacheableFamilyBag to accept leaveFamily and removeFamilyMember")
	}
	if validCacheableFamilyBag(map[string]any{
		"getFamilyDetails": "https://setup.icloud.com/setup/family/getFamilyDetails",
		"leaveFamily":      "https://evil.example.com/leave",
	}) {
		t.Fatalf("expected invalid leaveFamily URL to be rejected")
	}

	var bagCalls atomic.Int32
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			bagCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{
				"urls": map[string]any{
					"getFamilyDetails":       "https://setup.icloud.com/setup/family/freshDetails",
					"checkFamilyEligibility": "https://setup.icloud.com/setup/family/checkFamilyEligibility",
					"leaveFamily":            "https://setup.icloud.com/setup/mac/family/leaveFamily",
					"removeFamilyMember":     "https://setup.icloud.com/setup/mac/family/removeFamilyMember",
				},
			})
		case "/setup/family/staleDetails":
			w.WriteHeader(http.StatusNotFound)
		case "/setup/family/freshDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
		case "/setup/family/checkFamilyEligibility":
			writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	client.BagCache = NewFamilyBagCache(10 * time.Minute)
	client.BagCache.Set("global", map[string]any{
		"getFamilyDetails":       "https://setup.icloud.com/setup/family/staleDetails",
		"checkFamilyEligibility": "https://setup.icloud.com/setup/family/checkFamilyEligibility",
	})
	client.BagCache.Invalidate("global")
	if _, ok := client.BagCache.Get("global"); ok {
		t.Fatalf("expected global bag cache entry to be invalidated")
	}
	client.BagCache.Set("global", map[string]any{
		"getFamilyDetails":       "https://setup.icloud.com/setup/family/staleDetails",
		"checkFamilyEligibility": "https://setup.icloud.com/setup/family/checkFamilyEligibility",
	})

	snap, err := client.FetchFamily(context.Background(), familyTestCreds("u@example.com", "100001"))
	if err != nil {
		t.Fatalf("FetchFamily after bag 404 refresh failed: %v", err)
	}
	if snap.Member || !snap.Eligible || !snap.EligibilityKnown {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if bagCalls.Load() != 1 {
		t.Fatalf("expected 1 bag refetch after cached 404, got %d", bagCalls.Load())
	}
}

func TestCreateFamily_IdempotentAndConvergesOnWriteResponse(t *testing.T) {
	t.Run("already organizer returns idempotently without write", func(t *testing.T) {
		var createCalls atomic.Int32
		client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/configurations/init":
				writeJSON(t, w, http.StatusOK, testURLBag())
			case "/setup/family/getFamilyDetails":
				writeJSON(t, w, http.StatusOK, map[string]any{
					"is-member-of-family": true,
					"family-id":           "fam-existing",
					"family-members": []any{
						map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true},
					},
				})
			case "/setup/mac/family/createFamily":
				createCalls.Add(1)
				writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
			case "/setup/family/v2/macos/storage":
				writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
			case "/setup/family/getFamilySubscriptions":
				writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		})
		snap, err := client.CreateFamily(context.Background(), familyTestCreds("org@example.com", "100001"))
		if err != nil {
			t.Fatalf("CreateFamily idempotent failed: %v", err)
		}
		if !snap.Member || !snap.Organizer || createCalls.Load() != 0 {
			t.Fatalf("expected organizer snapshot with 0 writes, got snap=%+v writes=%d", snap, createCalls.Load())
		}
	})

	t.Run("write 200 without read confirmation returns unconfirmed", func(t *testing.T) {
		client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/configurations/init":
				writeJSON(t, w, http.StatusOK, testURLBag())
			case "/setup/family/getFamilyDetails":
				writeJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
			case "/setup/mac/family/createFamily":
				writeJSON(t, w, http.StatusOK, map[string]any{
					"status": 0,
					"family": map[string]any{"familyId": "fam-new", "organizer": "100001", "members": []any{"100001"}},
				})
			case "/setup/family/v2/macos/storage":
				writeJSON(t, w, http.StatusOK, testStoragePayload(false, false, false))
			case "/setup/family/getFamilySubscriptions":
				writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		})
		_, err := client.CreateFamily(context.Background(), familyTestCreds("org@example.com", "100001"))
		if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
			t.Fatalf("CreateFamily must return ErrFamilyWriteUnconfirmed when read never confirms, got %v", err)
		}
	})
}

func TestUpdateFamilyStorage_RefetchesDetailsAndConverges(t *testing.T) {
	var detailCalls atomic.Int32
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			detailCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-1",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true},
				},
			})
		case "/setup/family/v2/macos/updateStorage":
			writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		case "/setup/family/v2/macos/storage":
			// 第 1 次 readRoster 不调 storage；第 2 次确认（第 1 次 poll）未开启，第 3 次（第 2 次 poll）已开启。
			if detailCalls.Load() >= 3 {
				writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
			} else {
				writeJSON(t, w, http.StatusOK, testStoragePayload(false, true, false))
			}
		case "/setup/family/getFamilySubscriptions":
			if detailCalls.Load() >= 3 {
				writeJSON(t, w, http.StatusOK, map[string]any{
					"familySharedServices": []any{map[string]any{"name": "ICLOUD_STORAGE", "groupID": "1"}},
				})
			} else {
				writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
			}
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	snap, err := client.ShareICloudStorage(context.Background(), familyTestCreds("org@example.com", "100001"))
	if err != nil {
		t.Fatalf("ShareICloudStorage failed: %v", err)
	}
	if !snap.StorageParticipating || !snap.StorageEnabled || !snap.StorageSharedService {
		t.Fatalf("expected shared storage snapshot, got %+v", snap)
	}
	if detailCalls.Load() < 3 {
		t.Fatalf("expected getFamilyDetails to be refetched across confirm attempts, got %d calls", detailCalls.Load())
	}
}

func TestLeaveFamily_IdempotentAndResponseShapes(t *testing.T) {
	if !leaveResponseConfirmed(map[string]any{"status": 0}) {
		t.Fatalf("expected status=0 to confirm leave")
	}
	if !leaveResponseConfirmed(map[string]any{}) {
		t.Fatalf("expected empty object {} to confirm leave")
	}
	if leaveResponseConfirmed(map[string]any{"status": 1}) {
		t.Fatalf("expected status=1 not to confirm leave")
	}

	var leaveCalls atomic.Int32
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
		case "/setup/family/checkFamilyEligibility":
			writeJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
		case "/setup/mac/family/leaveFamily":
			leaveCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	snap, err := client.LeaveFamily(context.Background(), familyTestCreds("mem@example.com", "200002"))
	if err != nil {
		t.Fatalf("LeaveFamily when already non-member should succeed idempotently, got %v", err)
	}
	if snap.Member || !snap.EligibilityKnown || !snap.Eligible || leaveCalls.Load() != 0 {
		t.Fatalf("unexpected snapshot=%+v leaveCalls=%d", snap, leaveCalls.Load())
	}
}

func TestRemoveFamilyMember_FamilyMembersShapeAndPrecheckIdempotent(t *testing.T) {
	orgCreds := familyTestCreds("org@example.com", "100001")
	details, ok := detailsFromRemoveResponse(map[string]any{
		"status": 0,
		"family": map[string]any{
			"familyId":  "fam-9",
			"organizer": "100001",
			"members":   []any{"100001"},
		},
	}, orgCreds)
	if !ok || familyString(details["family-id"]) != "fam-9" || len(familyList(details["family-members"])) != 1 {
		t.Fatalf("expected detailsFromRemoveResponse to parse family.members, got ok=%v details=%v", ok, details)
	}

	var removeCalls atomic.Int32
	client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeJSON(t, w, http.StatusOK, testURLBag())
		case "/setup/family/getFamilyDetails":
			writeJSON(t, w, http.StatusOK, map[string]any{
				"is-member-of-family": true,
				"family-id":           "fam-9",
				"family-members": []any{
					map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true, "member-is-child-account": false},
				},
			})
		case "/setup/mac/family/removeFamilyMember":
			removeCalls.Add(1)
			writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		case "/setup/family/v2/macos/storage":
			writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
		case "/setup/family/getFamilySubscriptions":
			writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})
	snap, err := client.RemoveFamilyMemberWithIdentity(context.Background(), orgCreds, "200002", "gone@example.com")
	if err != nil {
		t.Fatalf("RemoveFamilyMemberWithIdentity should succeed idempotently when target already removed, got %v", err)
	}
	if !snap.Member || !snap.Organizer || snap.MembersCount != 1 || removeCalls.Load() != 0 {
		t.Fatalf("unexpected snap=%+v removeCalls=%d", snap, removeCalls.Load())
	}
}

func TestICloudMailSetupInspect_PreservesSessionExpired(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMisdirectedRequest, 450} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()
			client := NewICloudMailSetupClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, testNativeSecrets(), nil)
			_, err := client.Inspect(context.Background())
			if !errors.Is(err, ErrNativeSessionExpired) {
				t.Fatalf("status %d: expected ErrNativeSessionExpired, got %v", status, err)
			}
			if errors.Is(err, ErrNativeSetupBridgeRequired) {
				t.Fatalf("status %d: must not swallow ErrNativeSessionExpired as ErrNativeSetupBridgeRequired", status)
			}
		})
	}
}

func TestHME_421RiskBlockedAndEmptyMutation(t *testing.T) {
	err421 := parseNativeHMEError(http.StatusMisdirectedRequest, nil)
	if !errors.Is(err421, apple.ErrHMEAuthentication) {
		t.Fatalf("expected maildomainws 421 to map to apple.ErrHMEAuthentication, got %v", err421)
	}
	if errors.Is(err421, ErrNativeSessionExpired) {
		t.Fatalf("maildomainws 421 must not wrap ErrNativeSessionExpired (prevents forced native re-login), got %v", err421)
	}
	errRisk := parseNativeHMEError(http.StatusOK, []byte(`{"success":false,"error":{"errorCode":"-22421","errorMessage":"blocked"}}`))
	if !errors.Is(errRisk, ErrRiskBlocked) {
		t.Fatalf("expected -22421 to wrap ErrRiskBlocked, got %v", errRisk)
	}

	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			w.WriteHeader(http.StatusNoContent)
		case 1:
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	client := NewHMEClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, testNativeSecrets(), nil)
	if err := client.DeactivateAlias(context.Background(), "alias_123"); err != nil {
		t.Fatalf("DeactivateAlias should accept 204, got %v", err)
	}
	mode.Store(1)
	if err := client.DeactivateAlias(context.Background(), "alias_123"); err != nil {
		t.Fatalf("DeactivateAlias should accept empty 200, got %v", err)
	}
	mode.Store(2)
	if _, err := client.GenerateAlias(context.Background()); !errors.Is(err, apple.ErrInvalidResponse) {
		t.Fatalf("GenerateAlias should reject empty 204, got %v", err)
	}
}

func TestMailAndICloudPlus_421And450(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "450") {
			w.WriteHeader(450)
			return
		}
		w.WriteHeader(http.StatusMisdirectedRequest)
	}))
	defer srv.Close()
	tr := familyTestTransport{server: srv, base: srv.Client().Transport}
	mailClient := newNativeAccountSettings(tr, 5*time.Second, testNativeSecrets(), nil)
	if _, _, err := mailClient.request(context.Background(), http.MethodGet, "https://setup.icloud.com/test", nil); !errors.Is(err, ErrNativeSessionExpired) {
		t.Fatalf("mail 421: expected ErrNativeSessionExpired, got %v", err)
	}

	plusClient := NewStorageClient(tr, 5*time.Second, testNativeSecrets(), nil)
	if _, _, _, err := plusClient.request(context.Background(), http.MethodGet, "https://setup.icloud.com/421", false); !errors.Is(err, ErrNativeSessionExpired) {
		t.Fatalf("icloud_plus 421: expected ErrNativeSessionExpired, got %v", err)
	}
	if _, _, _, err := plusClient.request(context.Background(), http.MethodGet, "https://setup.icloud.com/450", false); !errors.Is(err, ErrNativeSessionExpired) {
		t.Fatalf("icloud_plus 450: expected ErrNativeSessionExpired, got %v", err)
	}
}

func TestAcceptNativeAccountTerms_204EmptyAndHTML(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		ct      string
		body    string
		wantErr bool
	}{
		{name: "204 no content", status: http.StatusNoContent},
		{name: "200 empty body", status: http.StatusOK, body: ""},
		{name: "200 html confirmation", status: http.StatusOK, ct: "text/html", body: "<html><body>Accepted</body></html>"},
		{name: "200 json success false", status: http.StatusOK, ct: "application/json", body: `{"success":false}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ct != "" {
					w.Header().Set("Content-Type", tc.ct)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			plan := &NativeAccountTermsPlan{
				Origin:     "https://setup.icloud.com",
				AppleID:    "user@example.com",
				SetupToken: "setup-tok",
			}
			_, err := AcceptNativeAccountTerms(context.Background(), plan, NativeAccountTermsInput{
				AppleID:   "user@example.com",
				Transport: familyTestTransport{server: srv, base: srv.Client().Transport},
				Timeout:   5 * time.Second,
			})
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected success, got %v", err)
			}
		})
	}
}

func TestStoreGiftCardPurchaseAndNCSub(t *testing.T) {
	if !storeDocumentExpired(map[string]any{"status": "403"}) || !storeDocumentExpired(map[string]any{"status": "421"}) {
		t.Fatalf("expected storeDocumentExpired to recognize 403 and 421")
	}
	if !storeDocumentRiskBlocked(map[string]any{"failureType": "-22421"}) {
		t.Fatalf("expected storeDocumentRiskBlocked to recognize -22421")
	}
	if !isStoreTermsAcceptedResponse(nil) || !isStoreTermsAcceptedResponse([]byte("  ")) {
		t.Fatalf("expected isStoreTermsAcceptedResponse to accept empty body")
	}

	identity := testStoreIdentity()
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/landing":
			w.WriteHeader(http.StatusMisdirectedRequest)
		case "/redeem":
			w.WriteHeader(http.StatusMisdirectedRequest)
		case "/WebObjects/MZFinance.woa/wa/buyProduct":
			switch mode.Load() {
			case 0:
				writeJSON(t, w, http.StatusOK, map[string]any{
					"failureType": "3038",
					"dialog": map[string]any{
						"message": "Please accept terms",
						"terms":   "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/termsPage?termsId=12345",
					},
				})
			case 1:
				w.WriteHeader(http.StatusNoContent)
			case 2:
				writeJSON(t, w, http.StatusOK, map[string]any{"failureType": "-22421"})
			default:
				w.WriteHeader(http.StatusMisdirectedRequest)
			}
		case "/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub":
			switch mode.Load() {
			case 0:
				w.WriteHeader(http.StatusNoContent)
			case 1:
				w.WriteHeader(http.StatusOK)
			case 2:
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<html><body>Updated</body></html>"))
			case 3:
				writeJSON(t, w, http.StatusOK, map[string]any{"failureType": "-22421"})
			case 4:
				w.WriteHeader(http.StatusMisdirectedRequest)
			}
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := NewStoreClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second)
	client.redeemLandingPage = "https://buy.itunes.apple.com/landing"
	if _, err := client.PrepareGiftCardRedeem(context.Background(), identity); !errors.Is(err, ErrStoreExpired) {
		t.Fatalf("PrepareGiftCardRedeem 421: expected ErrStoreExpired, got %v", err)
	}
	client.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
	client.sapBagGUID = identity.GUID
	client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
		return base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")), nil
	}
	if _, err := client.SubmitGiftCardRedeem(context.Background(), identity, "https://buy.itunes.apple.com/redeem", "X123456789012345"); !errors.Is(err, ErrStoreExpired) {
		t.Fatalf("SubmitGiftCardRedeem 421: expected ErrStoreExpired, got %v", err)
	}

	// buyProduct: 3038 + dialog with valid terms URL -> ErrPurchaseTerms
	mode.Store(0)
	if _, err := client.buyProduct(context.Background(), identity, map[string][]string{"offerName": {Offer50GB}}, false); !errors.Is(err, ErrPurchaseTerms) {
		t.Fatalf("buyProduct 3038+dialog: expected ErrPurchaseTerms, got %v", err)
	}
	// commerceRequest: 204 accepted
	mode.Store(1)
	if _, err := client.commerceRequest(context.Background(), identity, http.MethodPost, "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/buyProduct", "application/x-www-form-urlencoded", []byte("a=1")); err != nil {
		t.Fatalf("commerceRequest 204: expected nil err, got %v", err)
	}
	// commerceRequest: -22421 -> ErrRiskBlocked
	mode.Store(2)
	if _, err := client.commerceRequest(context.Background(), identity, http.MethodPost, "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/buyProduct", "application/x-www-form-urlencoded", []byte("a=1")); !errors.Is(err, ErrRiskBlocked) {
		t.Fatalf("commerceRequest -22421: expected ErrRiskBlocked, got %v", err)
	}
	// commerceRequest: 421 -> ErrStoreExpired
	mode.Store(3)
	if _, err := client.commerceRequest(context.Background(), identity, http.MethodPost, "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/buyProduct", "application/x-www-form-urlencoded", []byte("a=1")); !errors.Is(err, ErrStoreExpired) {
		t.Fatalf("commerceRequest 421: expected ErrStoreExpired, got %v", err)
	}

	// changeNCSub: 204, empty 200, HTML 200, -22421, 421
	finishURL := "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub?quota=6449562876"
	for _, m := range []int32{0, 1, 2} {
		mode.Store(m)
		if err := client.changeNCSub(context.Background(), identity, finishURL, "6449562876"); err != nil {
			t.Fatalf("changeNCSub mode %d: expected nil err, got %v", m, err)
		}
	}
	mode.Store(3)
	if err := client.changeNCSub(context.Background(), identity, finishURL, "6449562876"); !errors.Is(err, ErrRiskBlocked) {
		t.Fatalf("changeNCSub -22421: expected ErrRiskBlocked, got %v", err)
	}
	mode.Store(4)
	if err := client.changeNCSub(context.Background(), identity, finishURL, "6449562876"); !errors.Is(err, ErrStoreExpired) {
		t.Fatalf("changeNCSub 421: expected ErrStoreExpired, got %v", err)
	}
}
