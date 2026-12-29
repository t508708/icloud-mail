package applenative

import (
	"errors"
	"strconv"
	"strings"

	"icloud-api/internal/domain"
)

const DefaultDevicePresetID = "mba_13_intel_2020"

const legacyDevicePresetID = "legacy_mbp_2018"

type DevicePreset struct {
	Platform           string                       `json:"platform"`
	VerificationNote   string                       `json:"verification_note,omitempty"`
	ID                 string                       `json:"preset_id"`
	PresetRevision     int                          `json:"preset_revision"`
	SuggestedNames     []string                     `json:"suggested_names"`
	HardwareProfile    domain.DeviceHardwareProfile `json:"hardware_profile"`
	DisplayName        string                       `json:"display_name"`
	ReleaseYear        int                          `json:"release_year"`
	APSVerified        bool                         `json:"aps_verified"`
	GSAInitVerified    bool                         `json:"gsa_init_verified"`
	IconVerified       bool                         `json:"icon_verified"`
	AutoSelectEligible bool                         `json:"auto_select_eligible"`
}

const missingCDNIconVerificationNote = "Apple 官方设备图标 CDN 缺失该型号图标，已移出自动分配池（仅保留以兼容存量设备）"

var devicePresets = [...]DevicePreset{
	intelMacPreset("mbp_15_intel_2019", "MacBook Pro 15 (Intel, 2019)", "MacBook Pro", 2019, "MacBookPro15,1", "Mac-937A206F2EE63C01"),
	intelMacPreset("mbp_16_intel_2019", "MacBook Pro 16 (Intel, 2019)", "MacBook Pro", 2019, "MacBookPro16,1", "Mac-E1008331FDC96864"),
	withPresetRevision(
		intelMacPresetWithOS("mba_13_intel_2018", "MacBook Air 13 (Intel, 2018)", "MacBook Air", 2018, "MacBookAir8,1", "Mac-827FAC58A8FDFA22", "14.7.1", "23H222", 2000, "CFNetwork/1498.700.2 Darwin/23.6.0"),
		2,
	),
	intelMacPreset("mini_intel_2018", "Mac mini (Intel, 2018)", "Mac mini", 2018, "Macmini8,1", "Mac-7BA5B2DFE22DDD8C"),
	intelMacPresetWithOS("mbp_13_intel_2019", "MacBook Pro 13 (Intel, 2019, 4TB3)", "MacBook Pro", 2019, "MacBookPro15,2", "Mac-827FB448E656EC26", "13.6.7", "22G720", 1800, "CFNetwork/1410.1 Darwin/22.6.0"),
	intelMacPresetWithOS("mbp_13_2tb3_intel_2019", "MacBook Pro 13 (Intel, 2019, 2TB3)", "MacBook Pro", 2019, "MacBookPro15,4", "Mac-53FDB3D8DB8CA971", "14.4.1", "23E224", 2000, "CFNetwork/1494.0.7 Darwin/23.4.0"),
	withMissingCDNIcon(
		intelMacPresetWithOS("mbp_13_4tb3_intel_2020", "MacBook Pro 13 (Intel, 2020, 4TB3)", "MacBook Pro", 2020, "MacBookPro16,2", "Mac-5F9802EFE386AA28", "14.6.1", "23G93", 2000, "CFNetwork/1498.700.2 Darwin/23.6.0"),
	),
	withMissingCDNIcon(
		intelMacPresetWithOS("mbp_13_2tb3_intel_2020", "MacBook Pro 13 (Intel, 2020, 2TB3)", "MacBook Pro", 2020, "MacBookPro16,3", "Mac-E7203C0F68AA0004", "14.7.1", "23H222", 2000, "CFNetwork/1498.700.2 Darwin/23.6.0"),
	),
	intelMacPresetWithOS("mba_13_intel_2019", "MacBook Air 13 (Intel, 2019)", "MacBook Air", 2019, "MacBookAir8,2", "Mac-226CB3C6A851A671", "13.6.7", "22G720", 1800, "CFNetwork/1410.1 Darwin/22.6.0"),
	intelMacPresetWithOS("mba_13_intel_2020", "MacBook Air 13 (Intel, 2020)", "MacBook Air", 2020, "MacBookAir9,1", "Mac-0CFF9C7C2B63DF8D", "15.1.1", "24B91", 2100, "CFNetwork/1568.200.51 Darwin/24.1.0"),
	intelMacPresetWithOS("imac_27_intel_2019", "iMac 27 (Intel, 2019)", "iMac", 2019, "iMac19,1", "Mac-AA95B1DDAB278B95", "14.6.1", "23G93", 2000, "CFNetwork/1498.700.2 Darwin/23.6.0"),
	intelMacPresetWithOS("imac_27_intel_2020", "iMac 27 (Intel, 2020)", "iMac", 2020, "iMac20,1", "Mac-CFF7D910A743CAAF", "15.2", "24C101", 2100, "CFNetwork/1568.300.101 Darwin/24.2.0"),
	newDevicePreset("mbp_m4_2024", "MacBook Pro (M4, 2024)", "MacBook Pro", 2024, domain.DeviceHardwareProfile{
		ModelIdentifier: "Mac16,1", BoardID: "J604AP", OSVersion: "15.2", OSBuild: "24C101",
	}, "CFNetwork/1568.300.101 Darwin/24.2.0"),
	newDevicePreset("mba_m4_2025", "MacBook Air (M4, 2025)", "MacBook Air", 2025, domain.DeviceHardwareProfile{
		ModelIdentifier: "Mac16,12", BoardID: "J713AP", OSVersion: "15.4", OSBuild: "24E248",
	}, "CFNetwork/1568.500.101 Darwin/24.4.0"),
	newDevicePreset("mba_m3_2024", "MacBook Air (M3, 2024)", "MacBook Air", 2024, domain.DeviceHardwareProfile{
		ModelIdentifier: "Mac15,12", BoardID: "J613AP", OSVersion: "15.1", OSBuild: "24B83",
	}, "CFNetwork/1568.200.51 Darwin/24.1.0"),
	newDevicePreset("mini_m4_2024", "Mac mini (M4, 2024)", "Mac mini", 2024, domain.DeviceHardwareProfile{
		ModelIdentifier: "Mac16,10", BoardID: "J773gAP", OSVersion: "15.3", OSBuild: "24D60",
	}, "CFNetwork/1568.400.1 Darwin/24.3.0"),
	newDevicePreset("imac_m4_2024", "iMac (M4, 2024)", "iMac", 2024, domain.DeviceHardwareProfile{
		ModelIdentifier: "Mac16,3", BoardID: "J624AP", OSVersion: "15.2", OSBuild: "24C101",
	}, "CFNetwork/1568.300.101 Darwin/24.2.0"),
	macCatalogPreset("mbp_14_m4_pro_2024", "MacBook Pro 14 (M4 Pro, 2024)", "MacBook Pro", 2024, "Mac16,6", "J614sAP"),
	macCatalogPreset("mbp_16_m4_pro_2024", "MacBook Pro 16 (M4 Pro, 2024)", "MacBook Pro", 2024, "Mac16,7", "J616sAP"),
	macCatalogPreset("mbp_14_m3_pro_2023", "MacBook Pro 14 (M3 Pro, 2023)", "MacBook Pro", 2023, "Mac15,6", "J514sAP"),
	macCatalogPreset("mbp_16_m3_max_2023", "MacBook Pro 16 (M3 Max, 2023)", "MacBook Pro", 2023, "Mac15,9", "J516cAP"),
	macCatalogPreset("mbp_14_m2_pro_2023", "MacBook Pro 14 (M2 Pro, 2023)", "MacBook Pro", 2023, "Mac14,9", "J414sAP"),
	macCatalogPreset("mba_15_m3_2024", "MacBook Air 15 (M3, 2024)", "MacBook Air", 2024, "Mac15,13", "J615AP"),
	macCatalogPreset("mba_13_m2_2022", "MacBook Air 13 (M2, 2022)", "MacBook Air", 2022, "Mac14,2", "J413AP"),
	macCatalogPreset("studio_m2_max_2023", "Mac Studio (M2 Max, 2023)", "Mac Studio", 2023, "Mac14,13", "J475cAP"),
	macCatalogPreset("mini_m2_2023", "Mac mini (M2, 2023)", "Mac mini", 2023, "Mac14,3", "J473AP"),
	macCatalogPreset("imac_m3_2023", "iMac (M3, 2023)", "iMac", 2023, "Mac15,5", "J434AP"),
	mobileDevicePreset("iphone_16_pro_ios18", "iPhone 16 Pro", "ios", "iPhone17,1", "D93AP"),
	mobileDevicePreset("ipad_pro_m4_ipados18", "iPad Pro (M4)", "ipados", "iPad16,3", "J717AP"),
}

func withPresetRevision(preset DevicePreset, rev int) DevicePreset {
	preset.PresetRevision = rev
	preset.HardwareProfile.PresetRevision = rev
	return preset
}

func withMissingCDNIcon(preset DevicePreset) DevicePreset {
	preset.IconVerified = false
	preset.AutoSelectEligible = false
	preset.VerificationNote = missingCDNIconVerificationNote
	return preset
}

var legacyMBA13Intel2018Rev1Profile = intelMacPreset(
	"mba_13_intel_2018",
	"MacBook Air 13 (Intel, 2018)",
	"MacBook Air",
	2018,
	"MacBookAir8,1",
	"Mac-827FAC58A8FDFA22",
).HardwareProfile

// Apple silicon uses board configuration identifiers rather than Intel Mac board hashes.
func intelMacPreset(id, name, suggested string, year int, model, board string) DevicePreset {
	return intelMacPresetWithOS(id, name, suggested, year, model, board, "15.3.2", "24D81", 2100, "CFNetwork/1568.400.1 Darwin/24.3.0")
}

func intelMacPresetWithOS(id, name, suggested string, year int, model, board, osVersion, osBuild string, osBuildNum int, network string) DevicePreset {
	profile := domain.DeviceHardwareProfile{
		ModelIdentifier: model,
		BoardID:         board,
		OSVersion:       osVersion,
		OSBuild:         osBuild,
		OSBuildNum:      osBuildNum,
		HelperUserAgent: "com.apple.iCloudHelper/282 " + network,
		AKDUserAgent:    "akd/1.0 " + network,
		SetupUserAgent:  "Setup/1.0 " + network,
		PresetID:        id,
		PresetRevision:  1,
	}
	return DevicePreset{
		ID:                 id,
		PresetRevision:     1,
		SuggestedNames:     []string{suggested, "工作用 " + suggested},
		HardwareProfile:    profile,
		Platform:           "macos",
		DisplayName:        name,
		ReleaseYear:        year,
		APSVerified:        true,
		GSAInitVerified:    true,
		IconVerified:       true,
		AutoSelectEligible: true,
	}
}

// IsIntelMacModel reports whether the given Mac model identifier belongs to an x86_64 Intel Mac.
func IsIntelMacModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	for _, asPrefix := range []string{
		"mac13,", "mac14,", "mac15,", "mac16,", "mac17,",
		"macbookair10,", "macbookpro17,", "macbookpro18,",
		"macmini9,", "imac21,", "iphone", "ipad",
	} {
		if strings.HasPrefix(m, asPrefix) {
			return false
		}
	}
	return strings.HasPrefix(m, "mac") || strings.HasPrefix(m, "imac")
}

func macCatalogPreset(id, name, suggested string, year int, model, board string) DevicePreset {
	version, build, network := "15.1", "24B83", "CFNetwork/1568.200.51 Darwin/24.1.0"
	if strings.Contains(id, "_m4_") {
		version, build, network = "15.2", "24C101", "CFNetwork/1568.300.101 Darwin/24.2.0"
	}
	return newDevicePreset(id, name, suggested, year, domain.DeviceHardwareProfile{
		ModelIdentifier: model, BoardID: board, OSVersion: version, OSBuild: build,
	}, network)
}

func mobileDevicePreset(id, name, platform, model, board string) DevicePreset {
	return DevicePreset{ID: id, PresetRevision: 1, Platform: platform, DisplayName: name, ReleaseYear: 2024,
		SuggestedNames:     []string{name},
		IconVerified:       false,
		AutoSelectEligible: false,
		VerificationNote:   "当前本地 ClearADI Sidecar 与 APS 客户端证书链仅完成 macOS (akd/iCloudHelper) 协议栈验证，iOS/iPadOS 预设尚未通过 APS 与 GSA 签发验证，暂不支持用于签发推送证书",
		HardwareProfile:    domain.DeviceHardwareProfile{PresetID: id, PresetRevision: 1, ModelIdentifier: model, BoardID: board, OSVersion: "18.1", OSBuild: "22B83"}}
}

var ErrInvalidDevicePreset = errors.New("INVALID_DEVICE_PRESET")

func ResolveDevicePresetForCreation(id string) (DevicePreset, error) {
	if p, ok := GetDevicePreset(id); ok && p.Platform == "macos" && p.APSVerified && p.GSAInitVerified {
		return p, nil
	}
	return DevicePreset{}, ErrInvalidDevicePreset
}

var legacyDevicePreset = DevicePreset{
	ID: legacyDevicePresetID, Platform: "macos", PresetRevision: 1, DisplayName: "MacBook Pro (2018)", ReleaseYear: 2018,
	SuggestedNames: []string{"MacBook Pro"},
	HardwareProfile: domain.DeviceHardwareProfile{
		ModelIdentifier: "MacBookPro15,1", BoardID: "Mac-937A206F2EE63C01", OSVersion: "13.1", OSBuild: "22C65", OSBuildNum: 1800,
		HelperUserAgent: "com.apple.iCloudHelper/282 CFNetwork/1399 Darwin/22.1.0",
		AKDUserAgent:    "akd/1.0 CFNetwork/1399 Darwin/22.1.0",
		SetupUserAgent:  "Setup/1.0 CFNetwork/1399 Darwin/22.1.0",
		PresetID:        legacyDevicePresetID, PresetRevision: 1,
	},
}

func osBuildNumForVersion(osVersion string) int {
	majorPart, _, _ := strings.Cut(strings.TrimSpace(osVersion), ".")
	major, err := strconv.Atoi(majorPart)
	if err != nil {
		return 1800
	}
	switch {
	case major >= 15:
		return 2100
	case major == 14:
		return 2000
	default:
		return 1800
	}
}

func newDevicePreset(id, displayName, suggestedName string, year int, profile domain.DeviceHardwareProfile, network string) DevicePreset {
	profile.OSBuildNum = osBuildNumForVersion(profile.OSVersion)
	profile.HelperUserAgent = "com.apple.iCloudHelper/282 " + network
	profile.AKDUserAgent = "akd/1.0 " + network
	profile.SetupUserAgent = "Setup/1.0 " + network
	profile.PresetID, profile.PresetRevision = id, 1
	chip := "M4"
	if strings.Contains(id, "_m3_") {
		chip = "M3"
	} else if strings.Contains(id, "_m2_") {
		chip = "M2"
	}
	return DevicePreset{
		ID: id, PresetRevision: 1, SuggestedNames: []string{suggestedName, suggestedName + " (" + chip + ")", "工作用 " + suggestedName}, HardwareProfile: profile,
		Platform: "macos", DisplayName: displayName, ReleaseYear: year, APSVerified: true, GSAInitVerified: true, IconVerified: true, AutoSelectEligible: false,
	}
}

func copyDevicePreset(preset DevicePreset) DevicePreset {
	preset.SuggestedNames = append([]string(nil), preset.SuggestedNames...)
	return preset
}

func GetDevicePreset(id string) (DevicePreset, bool) {
	if id == legacyDevicePresetID {
		return copyDevicePreset(legacyDevicePreset), true
	}
	for _, preset := range devicePresets {
		if preset.ID == id {
			return copyDevicePreset(preset), true
		}
	}
	return DevicePreset{}, false
}

func ListDevicePresets() []DevicePreset {
	presets := make([]DevicePreset, 0, len(devicePresets))
	for _, preset := range devicePresets {
		presets = append(presets, copyDevicePreset(preset))
	}
	return presets
}

func ResolveDeviceHardwareProfile(secrets domain.NativeDeviceSecrets) domain.DeviceHardwareProfile {
	if secrets.HardwareProfile != nil {
		return *secrets.HardwareProfile
	}
	if secrets.DevicePresetID == "mba_13_intel_2018" && secrets.PresetRevision < 2 {
		return legacyMBA13Intel2018Rev1Profile
	}
	if preset, ok := GetDevicePreset(secrets.DevicePresetID); ok {
		return preset.HardwareProfile
	}
	// Identities saved before presets retain their original hardware.
	return legacyDevicePreset.HardwareProfile
}

// DeviceProfileIconHealth classifies a virtual device hardware profile's icon availability on Apple CDN.
func DeviceProfileIconHealth(model, boardID string) (status string, advisory string) {
	m := strings.TrimSpace(model)
	if m == "" {
		return "unknown", ""
	}
	if strings.EqualFold(m, "MacBookPro16,2") || strings.EqualFold(m, "MacBookPro16,3") {
		return "missing_cdn_icon", "当前虚拟设备型号在 Apple 官方图标服务中缺失图标，不影响正常收发与接码；如需在手机端正常显示图标，请在设备管理中手动安全更换设备档案"
	}
	lowerModel := strings.ToLower(m)
	if !IsIntelMacModel(m) && (strings.HasPrefix(lowerModel, "mac") || strings.HasPrefix(lowerModel, "imac")) {
		if strings.HasPrefix(strings.TrimSpace(boardID), "Mac-") {
			return "legacy_mixed_profile", "当前为早期生成的 Apple Silicon 虚拟设备且含旧版主板标识，部分 iOS 设备列表可能不显示图标，不影响正常收发与接码；如需修复图标显示，可择机手动安全更换设备档案"
		}
		return "partial_legacy_cdn", "当前为 Apple Silicon 虚拟设备，新版系统正常显示图标，部分旧版 iOS 列表可能回退空白，不影响正常使用"
	}
	for _, preset := range devicePresets {
		if preset.IconVerified && preset.AutoSelectEligible && strings.EqualFold(preset.HardwareProfile.ModelIdentifier, m) {
			return "verified", ""
		}
	}
	return "unknown", ""
}

func defaultDeviceHardwareProfile() domain.DeviceHardwareProfile {
	preset, _ := GetDevicePreset(DefaultDevicePresetID)
	return preset.HardwareProfile
}

func hardwareProfileForOSVersion(version string) (domain.DeviceHardwareProfile, bool) {
	for _, preset := range devicePresets {
		if preset.Platform == "macos" && preset.HardwareProfile.OSVersion == version {
			return preset.HardwareProfile, true
		}
	}
	if legacyDevicePreset.HardwareProfile.OSVersion == version {
		return legacyDevicePreset.HardwareProfile, true
	}
	return domain.DeviceHardwareProfile{}, false
}
