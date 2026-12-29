package applefamily

import (
	"context"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func (s *Service) saveDeviceListSnapshot(ctx context.Context, conn *familyConnection, devices []applenative.AccountDevice, visible bool) error {
	items := make([]domain.TrustedDeviceSnapshotItem, 0, len(devices))
	for _, device := range devices {
		items = append(items, domain.TrustedDeviceSnapshotItem{
			ID: device.ID, Name: device.Name, ModelName: device.ModelName,
			DeviceClass: device.DeviceClass, IconURL: device.IconURL,
			OSVersion: device.OSVersion, LastUpdated: device.LastUpdated, DeviceFingerprint: device.DeviceFingerprint,
			IdentityFingerprint: device.IdentityFingerprint,
			CurrentDevice:       device.CurrentDevice, SerialSuffix: device.SerialSuffix,
			IsTrustedDevice: device.IsTrustedDevice, SupportsVerificationCodes: device.SupportsVerificationCodes,
		})
	}
	return s.repo.SaveAppleDeviceListSnapshot(ctx, domain.AppleDeviceListSnapshot{
		AccountID: conn.account.ID, Devices: items, CurrentDeviceVisible: visible, SyncedAt: s.now(),
	}, accountAppleLoginID(conn.account), proxyRevision(conn.account))
}

func cachedAccountDevices(items []domain.TrustedDeviceSnapshotItem) []applenative.AccountDevice {
	devices := make([]applenative.AccountDevice, 0, len(items))
	for _, item := range items {
		devices = append(devices, applenative.NormalizeAccountDeviceDisplay(applenative.AccountDevice{
			ID: item.ID, Name: item.Name, ModelName: item.ModelName,
			DeviceClass: item.DeviceClass, IconURL: item.IconURL,
			OSVersion: item.OSVersion, LastUpdated: item.LastUpdated, DeviceFingerprint: item.DeviceFingerprint,
			IdentityFingerprint: item.IdentityFingerprint,
			CurrentDevice:       item.CurrentDevice, SerialSuffix: item.SerialSuffix,
			IsTrustedDevice: item.IsTrustedDevice, SupportsVerificationCodes: item.SupportsVerificationCodes,
		}))
	}
	return devices
}
