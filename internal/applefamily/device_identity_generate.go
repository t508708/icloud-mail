package applefamily

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type DeviceIdentityInput struct {
	PresetID           string `json:"preset_id"`
	DeviceName         string `json:"device_name"`
	SerialNumber       string `json:"serial_number"`
	IdentifierB64      string `json:"identifier_b64"`
	RegenerateIdentity bool   `json:"regenerate_identity"`
	ConfirmReplace     bool   `json:"confirm_replace"`
}

func (i DeviceIdentityInput) requested() bool {
	return i.PresetID != "" || i.DeviceName != "" || i.SerialNumber != "" || i.IdentifierB64 != "" || i.RegenerateIdentity
}

type DeviceIdentityPreview struct {
	PresetID        string `json:"preset_id"`
	PresetRevision  int    `json:"preset_revision"`
	Platform        string `json:"platform"`
	DisplayName     string `json:"display_name"`
	ModelIdentifier string `json:"model_identifier"`
	OSVersion       string `json:"os_version"`
	OSBuild         string `json:"os_build"`
	DeviceName      string `json:"device_name"`
	SerialNumber    string `json:"serial_number"`
	SerialSuffix    string `json:"serial_suffix"`
	IdentifierB64   string `json:"identifier_b64"`
	DeviceIDHash    string `json:"device_id_hash"`
	APSVerified     bool   `json:"aps_verified"`
	GSAInitVerified bool   `json:"gsa_init_verified"`
	MACAddressHex   string `json:"mac_address_hex,omitempty"`
	MLB             string `json:"mlb,omitempty"`
}

func normalizePresetID(id string) string {
	trimmed := strings.TrimSpace(id)
	if strings.EqualFold(trimmed, "auto") {
		return ""
	}
	return trimmed
}

func identityMACAndMLB(identity domain.NativeDeviceSecrets) (string, string) {
	var macHex string
	if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity.IdentifierB64)); err == nil && len(raw) == 16 {
		macVersion := identity.ProfileVersion
		if identity.IdentityVersion >= 3 && macVersion < 3 {
			macVersion = 3
		}
		if mac := applenative.DeriveProfileMAC(raw, macVersion); len(mac) == 6 {
			macHex = hex.EncodeToString(mac)
		}
		clear(raw)
	}
	var mlb string
	hw := applenative.ResolveDeviceHardwareProfile(identity)
	if applenative.IsIntelMacModel(hw.ModelIdentifier) && strings.TrimSpace(identity.SerialNumber) != "" {
		mlb = applenative.DeriveOpenCoreMLB(hw.ModelIdentifier, identity.SerialNumber)
	}
	return macHex, mlb
}

type uniqueIdentityRepository interface {
	ListNativeIdentityPeers(context.Context, int64) ([]store.NativeIdentityPeer, error)
	PublishUniqueNativeDevice(context.Context, string, domain.NativeDevice, string, int64, bool, bool, func([]store.NativeIdentityPeer) error) error
}

func deviceIdentityHash(encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	defer clear(raw)
	if err != nil || len(raw) != 16 {
		return "", store.ErrDeviceFirstInput
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:8]), nil
}

func serialSuffix(serial string) string {
	if len(serial) <= 4 {
		return serial
	}
	return serial[len(serial)-4:]
}

func explicitDeviceNameWithSerialSuffix(name, serial, hash string, attempt int) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return name
	}
	suffix := serialSuffix(serial)
	if suffix == "" {
		return name
	}
	if attempt > 0 && len(hash) >= 4 {
		suffix += "-" + strings.ToUpper(hash[:4])
	}
	return name + " · " + suffix
}

func defaultGeneratedDeviceName(preset applenative.DevicePreset, serial, hash string, raw [16]byte, attempt int) string {
	baseName := defaultTrustedDeviceName
	if len(preset.SuggestedNames) > 0 {
		baseName = preset.SuggestedNames[(int(raw[15])+attempt)%len(preset.SuggestedNames)]
	}
	tag := serialSuffix(serial)
	if applenative.IsIntelMacModel(preset.HardwareProfile.ModelIdentifier) && len(serial) == 12 {
		// 12-char Intel Mac serials (PPPYWSSSCCCC) have fixed 4-char model codes at [8:12];
		// use the per-unit unique week+instance segment [4:8] instead so device names do not exhaust.
		tag = serial[4:8]
		if attempt >= 4 && len(hash) >= 4 {
			tag = serial[3:8] + "-" + strings.ToUpper(hash[:4])
		}
	} else if attempt >= 4 && len(hash) >= 4 {
		tag = tag + "-" + strings.ToUpper(hash[:4])
	}
	if tag == "" {
		return baseName
	}
	return baseName + " · " + tag
}

func randomDevicePreset(id string, usage map[string]int) (applenative.DevicePreset, error) {
	id = normalizePresetID(id)
	if id != "" {
		return applenative.ResolveDevicePresetForCreation(id)
	}
	var eligible []applenative.DevicePreset
	var intelEligible []applenative.DevicePreset
	for _, p := range applenative.ListDevicePresets() {
		if p.Platform == "macos" && p.APSVerified && p.GSAInitVerified {
			eligible = append(eligible, p)
			if applenative.IsIntelMacModel(p.HardwareProfile.ModelIdentifier) {
				intelEligible = append(intelEligible, p)
			}
		}
	}
	if len(intelEligible) > 0 {
		eligible = intelEligible
	}
	if len(eligible) == 0 {
		return applenative.DevicePreset{}, applenative.ErrInvalidDevicePreset
	}
	if len(usage) > 0 {
		least := int(^uint(0) >> 1)
		for _, p := range eligible {
			least = min(least, usage[p.ID])
		}
		candidates := eligible[:0]
		for _, p := range eligible {
			if usage[p.ID] == least {
				candidates = append(candidates, p)
			}
		}
		eligible = candidates
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(eligible))))
	if err != nil {
		return applenative.DevicePreset{}, err
	}
	return eligible[n.Int64()], nil
}

func (s *Service) checkIdentityPeers(identity domain.NativeDeviceSecrets, peers []store.NativeIdentityPeer) error {
	var hash string
	if identity.IdentifierB64 != "" {
		var err error
		hash, err = deviceIdentityHash(identity.IdentifierB64)
		if err != nil {
			return err
		}
	}
	candMAC, candMLB := identityMACAndMLB(identity)
	for _, p := range peers {
		if hash != "" && hash == p.DeviceIDHash || identity.PreferredDeviceName != "" && identity.PreferredDeviceName == p.DeviceName {
			return store.ErrDeviceIdentityConflict
		}
		if p.Ciphertext == "" {
			continue
		}
		old, err := s.cipher.DecryptNativeDevice(p.AccountID, p.Ciphertext, p.AppleID)
		if err != nil {
			return errors.New("DEVICE_IDENTITY_INDEX_UNAVAILABLE")
		}
		oldHash, _ := deviceIdentityHash(old.IdentifierB64)
		oldMAC, oldMLB := identityMACAndMLB(old)
		if hash != "" && hash == oldHash || identity.IdentifierB64 != "" && identity.IdentifierB64 == old.IdentifierB64 ||
			identity.SerialNumber != "" && identity.SerialNumber == old.SerialNumber ||
			identity.PreferredDeviceName != "" && identity.PreferredDeviceName == old.PreferredDeviceName ||
			candMAC != "" && candMAC == oldMAC ||
			candMLB != "" && candMLB == oldMLB {
			return store.ErrDeviceIdentityConflict
		}
	}
	return nil
}

func (s *Service) generateDeviceIdentity(ctx context.Context, accountID int64, input DeviceIdentityInput) (domain.NativeDeviceSecrets, error) {
	var empty domain.NativeDeviceSecrets
	if _, err := deviceNameForProfile(input.DeviceName, empty); err != nil {
		return empty, err
	}
	if input.SerialNumber != "" {
		if len(input.SerialNumber) < 10 || len(input.SerialNumber) > 12 {
			return empty, store.ErrDeviceFirstInput
		}
		for _, c := range input.SerialNumber {
			if !strings.ContainsRune("0123456789ABCDEFGHJKLMNPQRSTUVWXYZ", c) {
				return empty, store.ErrDeviceFirstInput
			}
		}
	}
	if input.IdentifierB64 != "" {
		if _, err := deviceIdentityHash(input.IdentifierB64); err != nil {
			return empty, err
		}
	}
	repo, ok := s.repo.(uniqueIdentityRepository)
	if !ok {
		return empty, ErrAccountUnavailable
	}
	peers, err := repo.ListNativeIdentityPeers(ctx, accountID)
	if err != nil {
		return empty, err
	}
	explicit := domain.NativeDeviceSecrets{}
	if !input.RegenerateIdentity {
		explicit.SerialNumber, explicit.IdentifierB64 = input.SerialNumber, input.IdentifierB64
	}
	if err := s.checkIdentityPeers(explicit, peers); err != nil {
		return empty, err
	}
	presetID := normalizePresetID(input.PresetID)
	usage := make(map[string]int)
	usedHashes := make(map[string]struct{}, len(peers))
	usedIDs := make(map[string]struct{}, len(peers))
	usedSerials := make(map[string]struct{}, len(peers))
	usedNames := make(map[string]struct{}, len(peers))
	usedMACs := make(map[string]struct{}, len(peers))
	usedMLBs := make(map[string]struct{}, len(peers))
	for _, peer := range peers {
		if peer.DeviceIDHash != "" {
			usedHashes[peer.DeviceIDHash] = struct{}{}
		}
		if peer.DeviceName != "" {
			usedNames[peer.DeviceName] = struct{}{}
		}
		if peer.Ciphertext == "" {
			continue
		}
		old, err := s.cipher.DecryptNativeDevice(peer.AccountID, peer.Ciphertext, peer.AppleID)
		if err != nil {
			return empty, errors.New("DEVICE_IDENTITY_INDEX_UNAVAILABLE")
		}
		if presetID == "" {
			usage[old.DevicePresetID]++
		}
		if oldHash, hashErr := deviceIdentityHash(old.IdentifierB64); hashErr == nil && oldHash != "" {
			usedHashes[oldHash] = struct{}{}
		}
		if old.IdentifierB64 != "" {
			usedIDs[old.IdentifierB64] = struct{}{}
		}
		if old.SerialNumber != "" {
			usedSerials[old.SerialNumber] = struct{}{}
		}
		if old.PreferredDeviceName != "" {
			usedNames[old.PreferredDeviceName] = struct{}{}
		}
		oldMAC, oldMLB := identityMACAndMLB(old)
		if oldMAC != "" {
			usedMACs[oldMAC] = struct{}{}
		}
		if oldMLB != "" {
			usedMLBs[oldMLB] = struct{}{}
		}
	}
	for attempt := 0; attempt < 64; attempt++ {
		preset, err := randomDevicePreset(presetID, usage)
		if err != nil {
			return empty, err
		}
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return empty, err
		}
		identity := pinDevicePreset(domain.NativeDeviceSecrets{IdentityVersion: 3, ProfileVersion: 3}, preset)
		identity.IdentifierB64 = base64.StdEncoding.EncodeToString(raw[:])
		if applenative.IsIntelMacModel(preset.HardwareProfile.ModelIdentifier) {
			identity.SerialNumber = applenative.DeriveValidIntelMacSerial(preset.HardwareProfile.ModelIdentifier, sha256.Sum256(raw[:]))
		} else {
			identity.SerialNumber = deriveVirtualMacSerial(sha256.Sum256(raw[:]))
		}
		if !input.RegenerateIdentity {
			if input.IdentifierB64 != "" {
				identity.IdentifierB64 = input.IdentifierB64
			}
			if input.SerialNumber != "" {
				identity.SerialNumber = input.SerialNumber
			}
		}
		hash, err := deviceIdentityHash(identity.IdentifierB64)
		if err != nil {
			return empty, err
		}
		identity.PreferredDeviceName = strings.TrimSpace(input.DeviceName)
		if identity.PreferredDeviceName != "" {
			if _, clash := usedNames[identity.PreferredDeviceName]; clash {
				identity.PreferredDeviceName = explicitDeviceNameWithSerialSuffix(identity.PreferredDeviceName, identity.SerialNumber, hash, attempt)
			}
		}
		if identity.PreferredDeviceName == "" {
			identity.PreferredDeviceName = defaultGeneratedDeviceName(preset, identity.SerialNumber, hash, raw, attempt)
		}
		candMAC, candMLB := identityMACAndMLB(identity)
		if _, clash := usedHashes[hash]; clash {
			continue
		}
		if _, clash := usedIDs[identity.IdentifierB64]; clash {
			continue
		}
		if identity.SerialNumber != "" {
			if _, clash := usedSerials[identity.SerialNumber]; clash {
				continue
			}
		}
		if identity.PreferredDeviceName != "" {
			if _, clash := usedNames[identity.PreferredDeviceName]; clash {
				continue
			}
		}
		if candMAC != "" {
			if _, clash := usedMACs[candMAC]; clash {
				continue
			}
		}
		if candMLB != "" {
			if _, clash := usedMLBs[candMLB]; clash {
				continue
			}
		}
		return identity, nil
	}
	return empty, store.ErrDeviceIdentityConflict
}

func (s *Service) PreviewDeviceIdentity(ctx context.Context, accountID int64, presetID string) (DeviceIdentityPreview, error) {
	if accountID > 0 {
		if _, err := s.apsAccount(ctx, accountID); err != nil {
			return DeviceIdentityPreview{}, err
		}
	}
	i, err := s.generateDeviceIdentity(ctx, accountID, DeviceIdentityInput{PresetID: presetID})
	if err != nil {
		return DeviceIdentityPreview{}, err
	}
	p, _ := applenative.GetDevicePreset(i.DevicePresetID)
	hash, _ := deviceIdentityHash(i.IdentifierB64)
	macHex, mlb := identityMACAndMLB(i)
	return DeviceIdentityPreview{PresetID: p.ID, PresetRevision: p.PresetRevision, Platform: p.Platform, DisplayName: p.DisplayName,
		ModelIdentifier: p.HardwareProfile.ModelIdentifier, OSVersion: p.HardwareProfile.OSVersion, OSBuild: p.HardwareProfile.OSBuild,
		DeviceName: i.PreferredDeviceName, SerialNumber: i.SerialNumber, SerialSuffix: serialSuffix(i.SerialNumber), IdentifierB64: i.IdentifierB64,
		DeviceIDHash: hash, APSVerified: p.APSVerified, GSAInitVerified: p.GSAInitVerified, MACAddressHex: macHex, MLB: mlb}, nil
}
