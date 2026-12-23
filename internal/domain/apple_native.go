package domain

import (
	"strings"
	"time"
)

type DeviceHardwareProfile struct {
	ModelIdentifier string `json:"model_identifier"`
	BoardID         string `json:"board_id"`
	OSVersion       string `json:"os_version"`
	OSBuild         string `json:"os_build"`
	OSBuildNum      int    `json:"os_build_num"`
	HelperUserAgent string `json:"helper_user_agent"`
	AKDUserAgent    string `json:"akd_user_agent"`
	SetupUserAgent  string `json:"setup_user_agent"`
	PresetID        string `json:"preset_id"`
	PresetRevision  int    `json:"preset_revision"`
}

// NativeDeviceSecrets and NativeSessionSecrets are only serialized into
// account-bound ciphertext. API responses use the summary types below.
type NativeDeviceSecrets struct {
	ProfileVersion      int                    `json:"profile_version,omitempty"`
	IdentityVersion     int                    `json:"identity_version,omitempty"`
	IdentifierB64       string                 `json:"identifier_b64"`
	SerialNumber        string                 `json:"serial_number,omitempty"`
	PreferredDeviceName string                 `json:"preferred_device_name,omitempty"`
	AdiPBB64            string                 `json:"adi_pb_b64"`
	AnisetteServer      string                 `json:"anisette_server"`
	APSCertPEM          string                 `json:"aps_cert_pem,omitempty"`
	APSKeyPEM           string                 `json:"aps_key_pem,omitempty"`
	APSTokenB64         string                 `json:"aps_token_b64,omitempty"`
	DevicePresetID      string                 `json:"device_preset_id,omitempty"`
	PresetRevision      int                    `json:"preset_revision,omitempty"`
	HardwareProfile     *DeviceHardwareProfile `json:"hardware_profile,omitempty"`
}

type NativeSessionSecrets struct {
	AppleID             string               `json:"apple_id"`
	ADSID               string               `json:"adsid"`
	DSID                string               `json:"dsid"`
	MMEAuthToken        string               `json:"mme_auth_token"`
	CloudKitToken       string               `json:"cloudkit_token,omitempty"`
	GSTokens            map[string]string    `json:"gs_tokens"`
	GSACookies          []NativeCookie       `json:"gsa_cookies,omitempty"`
	GSAAppSession       *NativeGSAAppSession `json:"gsa_app_session,omitempty"`
	DeviceIdentityToken string               `json:"device_identity_token,omitempty"`
	ServiceDataURLs     map[string]string    `json:"service_data_urls,omitempty"`
	DelegateProfile     string               `json:"delegate_profile"`
	AuthenticatedAt     time.Time            `json:"authenticated_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
}

// NormalizeAuthoritativeRegion returns "cn" or "global" when raw names a valid
// Apple partition, or "" otherwise.
func NormalizeAuthoritativeRegion(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cn", "chn", "china":
		return "cn"
	case "global":
		return "global"
	default:
		return ""
	}
}

// RegionForCountry accepts explicit two- or three-letter Apple country codes.
func RegionForCountry(raw string) string {
	country := strings.ToUpper(strings.TrimSpace(raw))
	if country == "CN" || country == "CHN" {
		return "cn"
	}
	if len(country) != 2 && len(country) != 3 {
		return ""
	}
	for _, c := range country {
		if c < 'A' || c > 'Z' {
			return ""
		}
	}
	return "global"
}

// ResolveAuthoritativeRegion prefers verified iCloud partition evidence
// (authenticated web session, then native delegate URLs) over account country
// codes, because CHN-country accounts can still be hosted on global icloud.com.
func ResolveAuthoritativeRegion(plusCountry, nativeRegion, accountRegion, webRegion string) string {
	for _, raw := range []string{webRegion, nativeRegion, accountRegion} {
		if region := NormalizeAuthoritativeRegion(raw); region != "" {
			return region
		}
	}
	return RegionForCountry(plusCountry)
}

// AuthoritativeRegion infers the verified iCloud partition ("cn" or "global")
// from Apple delegate URLs first, falling back to country markers only when no
// explicit iCloud service host is recorded.
func (s NativeSessionSecrets) AuthoritativeRegion() string {
	hasGlobalURL := false
	for _, raw := range s.ServiceDataURLs {
		lower := strings.ToLower(strings.TrimSpace(raw))
		if strings.Contains(lower, ".icloud.com.cn") || strings.HasSuffix(lower, "//icloud.com.cn") {
			return "cn"
		}
		if strings.Contains(lower, ".icloud.com") {
			hasGlobalURL = true
		}
	}
	// nativeSetupRegion 由实际命中的 setup 服务主机写入，与账号注册国家码解耦。
	if region := NormalizeAuthoritativeRegion(s.ServiceDataURLs["nativeSetupRegion"]); region != "" {
		return region
	}
	if hasGlobalURL {
		return "global"
	}
	region := RegionForCountry(s.ServiceDataURLs["nativeCountry"])
	if region == "" {
		region = RegionForCountry(s.GSTokens["nativeCountry"])
	}
	return region
}

// NativeGSAAppSession stays inside the account-bound encrypted session. It can
// exchange service tokens without starting SRP or requesting a verification code.
type NativeGSAAppSession struct {
	IdentityToken string `json:"identity_token"`
	SessionKey    []byte `json:"session_key,omitempty"`
	Ticket        []byte `json:"ticket,omitempty"`
}

func (s *NativeGSAAppSession) Clear() {
	clear(s.SessionKey)
	clear(s.Ticket)
	*s = NativeGSAAppSession{}
}

type NativeCookie struct {
	URL   string `json:"url"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type NativeDevice struct {
	AccountID        int64     `json:"account_id"`
	Provider         string    `json:"provider"`
	DeviceIDHash     string    `json:"device_id_hash"`
	Provisioned      bool      `json:"provisioned"`
	HasAPSCredential bool      `json:"has_aps_credential"`
	DeviceCiphertext string    `json:"-"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type NativeSession struct {
	AccountID int64 `json:"account_id"`
	// AccountEmail optionally binds the mailbox source; AppleID always binds login identity.
	AccountEmail      string     `json:"-"`
	AppleID           string     `json:"-"`
	Status            string     `json:"status"`
	HasMMEToken       bool       `json:"has_mme_token"`
	HasFamilyToken    bool       `json:"has_family_token"`
	DelegateProfile   string     `json:"delegate_profile"`
	LastErrorCode     string     `json:"last_error_code"`
	SessionCiphertext string     `json:"-"`
	AuthenticatedAt   *time.Time `json:"authenticated_at"`
	LastValidatedAt   *time.Time `json:"last_validated_at"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type FamilySnapshot struct {
	FamilyGroupKey            string         `json:"family_group_key"`
	MembershipStatus          string         `json:"membership_status"`
	StorageTotalBytes         int64          `json:"storage_total_bytes"`
	ManagedMemberCount        int            `json:"managed_member_count"`
	ExternalMemberCount       int            `json:"external_member_count"`
	KnownMembersUsedBytes     int64          `json:"known_members_used_bytes"`
	SharedOrUnattributedBytes *int64         `json:"shared_or_unattributed_bytes"`
	StorageUsedBytes          *int64         `json:"storage_used_bytes"`
	Members                   []FamilyMember `json:"members"`
	AccountID                 int64          `json:"account_id"`
	Member                    bool           `json:"member"`
	Organizer                 bool           `json:"organizer"`
	Eligible                  bool           `json:"eligible"`
	EligibilityKnown          bool           `json:"eligibility_known"`
	MembersCount              int            `json:"members_count"`
	OrganizersCount           int            `json:"organizers_count"`
	SelfCount                 int            `json:"self_count"`
	ChildrenCount             int            `json:"children_count"`
	InvitationsCount          int            `json:"invitations_count"`
	PendingCount              int            `json:"pending_count"`
	StorageKnown              bool           `json:"storage_known"`
	StorageParticipating      bool           `json:"storage_participating"`
	StorageAvailable          bool           `json:"storage_available"`
	StorageEnabled            bool           `json:"storage_enabled"`
	StorageBytes              int64          `json:"storage_bytes"`
	StorageSharedService      bool           `json:"storage_shared_service"`
	StorageSource             string         `json:"storage_source"`
	StorageSourceLabel        string         `json:"storage_source_label,omitempty"`
	StorageSourceLabelEN      string         `json:"storage_source_label_en,omitempty"`
	CanSwitchStorageSource    bool           `json:"can_switch_storage_source"`
	MembersAccountedBytes     int64          `json:"members_accounted_bytes,omitempty"`
	SharedOrOtherUsedBytes    *int64         `json:"shared_or_other_used_bytes,omitempty"`
	PurchaseSharingKnown      bool           `json:"purchase_sharing_known"`
	PurchaseSharingEnabled    bool           `json:"purchase_sharing_enabled"`
	LocationSharingKnown      bool           `json:"location_sharing_known"`
	LocationSharingEnabled    bool           `json:"location_sharing_enabled"`
	APSTokenUsed              bool           `json:"aps_token_used"`
	LastErrorCode             string         `json:"last_error_code"`
	CheckedAt                 time.Time      `json:"checked_at"`
	UpdatedAt                 time.Time      `json:"updated_at"`
}
