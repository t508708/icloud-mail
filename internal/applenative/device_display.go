package applenative

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const maxRealisticIOSMajor = 26

var deviceWindowsCompat = regexp.MustCompile(`(?i)^(?:Windows(?:\s+PC)?\s*;?\s*)?\(?\s*(?:NT\s*)?6\.2\s*(?:\+\)?|\(\s*0\s*,\s*0\s*\))$`)
var deviceIOSVersion = regexp.MustCompile(`(?i)^(?:(iOS|iPadOS)\s*)?(\d+(?:\.\d+)*)$`)
var deviceOwnerPlaceholder = regexp.MustCompile(`(?i)^(?:无[^的]*的\s*)+(iPhone|iPad)(\b.*)$`)
var deviceShortSuffix = regexp.MustCompile(`^[A-Za-z0-9]{4}$`)

func cleanDeviceLabel(label string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, label))
}

// NormalizeAccountDeviceDisplay only changes display labels, never protocol identity.
func NormalizeAccountDeviceDisplay(device AccountDevice) AccountDevice {
	device.Name = cleanDeviceLabel(device.Name)
	device.ModelName = cleanDeviceLabel(device.ModelName)
	device.OSVersion = cleanDeviceLabel(device.OSVersion)
	if parts := deviceOwnerPlaceholder.FindStringSubmatch(device.Name); len(parts) > 0 {
		device.Name = parts[1] + parts[2]
	}
	labels := strings.ToLower(device.Name + " " + device.ModelName + " " + device.OSVersion)
	if strings.Contains(labels, "windows") && (deviceWindowsCompat.MatchString(device.OSVersion) ||
		deviceWindowsCompat.MatchString(device.ModelName) || deviceWindowsCompat.MatchString(device.Name)) {
		device.OSVersion = "Windows 10/11"
		device.ModelName = "Windows 10/11 PC"
		device.Name = device.ModelName
		switch {
		case strings.Contains(labels, "icloud for windows"):
			device.Name += " (iCloud for Windows)"
		case strings.Contains(labels, "web"):
			device.Name += " (Web)"
		}
		for _, candidate := range []string{device.SerialSuffix, device.ID, device.DeviceFingerprint} {
			if suffix := maskSerialSuffix(candidate); deviceShortSuffix.MatchString(suffix) {
				device.Name += " · " + suffix
				break
			}
		}
	}
	if !strings.Contains(labels, "ios") && !strings.Contains(labels, "iphone") && !strings.Contains(labels, "ipad") {
		return device
	}
	version := deviceIOSVersion.FindStringSubmatch(device.OSVersion)
	if version == nil {
		return device
	}
	prefix, raw := version[1], version[2]
	majorText, _, _ := strings.Cut(raw, ".")
	// The regex guarantees decimal digits; overflow also exceeds the display cap.
	major, _ := strconv.ParseUint(majorText, 10, 64)
	if major > maxRealisticIOSMajor {
		family := "iOS"
		if strings.EqualFold(prefix, "iPadOS") || (prefix == "" && strings.Contains(strings.ToLower(device.ModelName), "ipad")) {
			family = "iPadOS"
		}
		device.OSVersion = family + " " + strconv.Itoa(maxRealisticIOSMajor) + " (Reported " + raw + ")"
	}
	return device
}
