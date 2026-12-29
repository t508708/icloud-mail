package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakeDoctorRepo struct {
	*fakeAntiBanHTTPTestRepo
	accounts     map[int64]domain.Account
	devices      map[int64]domain.NativeDevice
	capabilities map[int64][]store.CapabilitySession
}

func newFakeDoctorRepo() *fakeDoctorRepo {
	return &fakeDoctorRepo{
		fakeAntiBanHTTPTestRepo: newFakeAntiBanHTTPTestRepo(),
		accounts:                make(map[int64]domain.Account),
		devices:                 make(map[int64]domain.NativeDevice),
		capabilities:            make(map[int64][]store.CapabilitySession),
	}
}

func (r *fakeDoctorRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	acc, ok := r.accounts[id]
	if !ok {
		return domain.Account{}, sql.ErrNoRows
	}
	return acc, nil
}

func (r *fakeDoctorRepo) CreateAccount(_ context.Context, acc domain.Account) (domain.Account, error) {
	r.accounts[acc.ID] = acc
	return acc, nil
}

func (r *fakeDoctorRepo) DeleteAccount(_ context.Context, id int64) error {
	delete(r.accounts, id)
	return nil
}

func (r *fakeDoctorRepo) GetAccountByEmail(_ context.Context, email string) (domain.Account, error) {
	for _, acc := range r.accounts {
		if acc.Email == email {
			return acc, nil
		}
	}
	return domain.Account{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	dev, ok := r.devices[id]
	if !ok {
		return domain.NativeDevice{}, sql.ErrNoRows
	}
	return dev, nil
}

func (r *fakeDoctorRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetAppleWebSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetAppleAccountSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetAccountAutoLoginConfig(_ context.Context, _ int64) (domain.AccountAutoLoginConfig, error) {
	return domain.AccountAutoLoginConfig{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) UpdateAccountAutoLoginConfig(_ context.Context, _ domain.AccountAutoLoginConfig) error {
	return nil
}

func (r *fakeDoctorRepo) CreateDeviceGeneration(_ context.Context, g store.DeviceGeneration) (store.DeviceGeneration, error) {
	return g, nil
}

func (r *fakeDoctorRepo) GetLatestDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) GetActiveDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, sql.ErrNoRows
}

func (r *fakeDoctorRepo) ActivateDeviceGeneration(_ context.Context, _ store.DeviceGeneration) error {
	return nil
}

func (r *fakeDoctorRepo) ListCapabilitySessions(_ context.Context, accountID int64) ([]store.CapabilitySession, error) {
	return r.capabilities[accountID], nil
}

func (r *fakeDoctorRepo) SaveCapabilitySession(_ context.Context, sess store.CapabilitySession) error {
	r.capabilities[sess.AccountID] = append(r.capabilities[sess.AccountID], sess)
	return nil
}

func (r *fakeDoctorRepo) LastTrusted2FASuccessAt(_ context.Context, _ int64) (*time.Time, error) {
	return nil, nil
}

func TestAdminDeviceDoctorIconHealthAndAdvisories(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	repo := newFakeDoctorRepo()
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatalf("secure.NewCipher: %v", err)
	}
	familySvc := applefamily.New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	srv := &Server{
		cipher:        cipher,
		familyService: familySvc,
		now:           func() time.Time { return now },
	}

	seedAccount := func(id int64, email string, secrets *domain.NativeDeviceSecrets) domain.Account {
		t.Helper()
		acc := domain.Account{
			ID:           id,
			Email:        email,
			AppleLoginID: email,
			Name:         email,
			Enabled:      true,
			MailboxType:  domain.MailboxTypeICloud,
			ReceiveMode:  domain.ReceiveModeNone,
		}
		repo.accounts[id] = acc
		if secrets != nil {
			ct, err := cipher.EncryptNativeDevice(acc.ID, *secrets, email)
			if err != nil {
				t.Fatalf("EncryptNativeDevice: %v", err)
			}
			repo.devices[id] = domain.NativeDevice{
				AccountID:        acc.ID,
				Provider:         "sidecar_adi",
				DeviceCiphertext: ct,
				Provisioned:      true,
				UpdatedAt:        now,
			}
		}
		return acc
	}

	// 1. Account with MacBookPro16,2 reports missing_cdn_icon + advisory without degrading overall_status or adding conflicts.
	p162, ok := applenative.GetDevicePreset("mbp_13_4tb3_intel_2020")
	if !ok {
		t.Fatal("missing mbp_13_4tb3_intel_2020 preset")
	}
	hw162 := p162.HardwareProfile
	acc162 := seedAccount(1, "mbp162@icloud.com", &domain.NativeDeviceSecrets{
		DevicePresetID:  p162.ID,
		PresetRevision:  p162.PresetRevision,
		HardwareProfile: &hw162,
		SerialNumber:    "C02TEST1JHCC",
		IdentifierB64:   "AQIDBAUGBwgJCgsMDQ4PEA==",
		IdentityVersion: 3,
		ProfileVersion:  3,
	})

	p151, ok := applenative.GetDevicePreset("mbp_15_intel_2019")
	if !ok {
		t.Fatal("missing mbp_15_intel_2019 preset")
	}
	hw151 := p151.HardwareProfile
	acc151 := seedAccount(2, "mbp151@icloud.com", &domain.NativeDeviceSecrets{
		DevicePresetID:  p151.ID,
		PresetRevision:  p151.PresetRevision,
		HardwareProfile: &hw151,
		SerialNumber:    "C02TEST2MD6R",
		IdentifierB64:   "EBESExQVFhcYGRobHB0eHw==",
		IdentityVersion: 3,
		ProfileVersion:  3,
	})

	doc162, err := srv.accountDeviceDoctorWithStore(ctx, repo, acc162.ID, false)
	if err != nil {
		t.Fatalf("accountDeviceDoctor(16,2): %v", err)
	}
	doc151, err := srv.accountDeviceDoctorWithStore(ctx, repo, acc151.ID, false)
	if err != nil {
		t.Fatalf("accountDeviceDoctor(15,1): %v", err)
	}

	dev162 := doc162["device"].(gin.H)
	if dev162["preset_id"] != "mbp_13_4tb3_intel_2020" {
		t.Fatalf("preset_id=%v want mbp_13_4tb3_intel_2020", dev162["preset_id"])
	}
	if dev162["icon_status"] != "missing_cdn_icon" {
		t.Fatalf("icon_status=%v want missing_cdn_icon", dev162["icon_status"])
	}
	if dev162["icon_advisory"] == "" {
		t.Fatal("expected non-empty icon_advisory for MacBookPro16,2")
	}
	adv162 := doc162["advisories"].([]string)
	if len(adv162) != 1 || adv162[0] != dev162["icon_advisory"] {
		t.Fatalf("advisories=%v want single icon advisory", adv162)
	}
	if doc162["overall_status"] != doc151["overall_status"] {
		t.Fatalf("missing_cdn_icon must not degrade overall_status: 16,2=%v vs 15,1=%v", doc162["overall_status"], doc151["overall_status"])
	}
	route162 := doc162["service_route"].(gin.H)
	if route162["persona_consistent"] != true {
		t.Fatalf("missing_cdn_icon must not break persona_consistent: %+v", route162)
	}
	if conflicts, _ := route162["conflicts"].([]string); len(conflicts) != 0 {
		t.Fatalf("missing_cdn_icon must not pollute conflicts: %v", conflicts)
	}

	// Verified preset returns icon_status="verified" and empty non-nil advisories ([] in JSON).
	dev151 := doc151["device"].(gin.H)
	if dev151["icon_status"] != "verified" || dev151["icon_advisory"] != "" {
		t.Fatalf("verified preset unexpected icon fields: %+v", dev151)
	}
	raw151, err := json.Marshal(doc151)
	if err != nil {
		t.Fatalf("json.Marshal(doc151): %v", err)
	}
	if !bytes.Contains(raw151, []byte(`"advisories":[]`)) {
		t.Fatalf("expected JSON advisories:[], got %s", raw151)
	}

	// 2. Account without native device returns icon_status="unknown" and advisories=[] (non-nil).
	accNoDev := seedAccount(3, "nodev@icloud.com", nil)
	docNoDev, err := srv.accountDeviceDoctorWithStore(ctx, repo, accNoDev.ID, false)
	if err != nil {
		t.Fatalf("accountDeviceDoctor(no device): %v", err)
	}
	devNoDev := docNoDev["device"].(gin.H)
	if devNoDev["icon_status"] != "unknown" || devNoDev["icon_advisory"] != "" {
		t.Fatalf("no-device icon fields=%+v want unknown/empty", devNoDev)
	}
	rawNoDev, err := json.Marshal(docNoDev)
	if err != nil {
		t.Fatalf("json.Marshal(docNoDev): %v", err)
	}
	if !bytes.Contains(rawNoDev, []byte(`"advisories":[]`)) {
		t.Fatalf("no-device expected JSON advisories:[], got %s", rawNoDev)
	}

	// 3. Legacy mixed Apple Silicon profile (Mac16,1 + Mac-* board ID) surfaces advisory without conflicts.
	accMixed := seedAccount(4, "mixed@icloud.com", &domain.NativeDeviceSecrets{
		DevicePresetID: "mbp_m4_2024",
		PresetRevision: 1,
		HardwareProfile: &domain.DeviceHardwareProfile{
			PresetID:        "mbp_m4_2024",
			PresetRevision:  1,
			ModelIdentifier: "Mac16,1",
			BoardID:         "Mac-937A206F2EE63C01",
			OSVersion:       "15.2",
			OSBuild:         "24C101",
		},
		SerialNumber:    "C02MIXED1234",
		IdentifierB64:   "ICEiIyQlJicoKSorLC0uLw==",
		IdentityVersion: 2,
		ProfileVersion:  2,
	})
	docMixed, err := srv.accountDeviceDoctorWithStore(ctx, repo, accMixed.ID, false)
	if err != nil {
		t.Fatalf("accountDeviceDoctor(mixed): %v", err)
	}
	devMixed := docMixed["device"].(gin.H)
	if devMixed["icon_status"] != "legacy_mixed_profile" || len(docMixed["advisories"].([]string)) != 1 {
		t.Fatalf("legacy mixed profile expected advisory, got device=%+v advisories=%v", devMixed, docMixed["advisories"])
	}
	if docMixed["overall_status"] != doc151["overall_status"] {
		t.Fatalf("legacy_mixed_profile must not degrade overall_status: mixed=%v vs 15,1=%v", docMixed["overall_status"], doc151["overall_status"])
	}
}
