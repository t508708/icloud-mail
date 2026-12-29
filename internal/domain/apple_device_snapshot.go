package domain

import "time"

// TrustedDeviceSnapshotItem contains only the device fields retained for local display.
type TrustedDeviceSnapshotItem struct {
	ID                        string `json:"id"`
	Name                      string `json:"name"`
	ModelName                 string `json:"model_name"`
	DeviceClass               string `json:"device_class,omitempty"`
	IconURL                   string `json:"icon_url,omitempty"`
	OSVersion                 string `json:"os_version,omitempty"`
	LastUpdated               string `json:"last_updated,omitempty"`
	DeviceFingerprint         string `json:"device_fingerprint,omitempty"`
	IdentityFingerprint       string `json:"identity_fingerprint,omitempty"`
	CurrentDevice             bool   `json:"current_device"`
	SerialSuffix              string `json:"serial_suffix"`
	IsTrustedDevice           bool   `json:"is_trusted_device"`
	SupportsVerificationCodes bool   `json:"supports_verification_codes"`
}

type AppleDeviceListSnapshot struct {
	AccountID            int64
	Devices              []TrustedDeviceSnapshotItem
	CurrentDeviceVisible bool
	SyncedAt             time.Time
}
