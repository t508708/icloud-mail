package applenative

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var deviceWindowsCompat = regexp.MustCompile(`(?i)^(?:Windows(?:\s+PC)?\s*;?\s*)?\(?\s*(?:NT\s*)?6\.2\s*(?:\+\)?|\(\s*0\s*,\s*0\s*\))$`)
var deviceIOSVersion = regexp.MustCompile(`(?i)^(?:iOS\s*)?(\d+)(?:\.\d+)*$`)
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
	ios := strings.Contains(strings.ToLower(device.Name+" "+device.ModelName+" "+device.OSVersion), "ios") ||
		strings.Contains(strings.ToLower(device.ModelName), "iphone") || strings.Contains(strings.ToLower(device.ModelName), "ipad")
	if version := deviceIOSVersion.FindStringSubmatch(device.OSVersion); ios && len(version) > 0 {
		if major, err := strconv.Atoi(version[1]); err == nil && major >= 26 {
			mapped := major - 9
			raw := strings.TrimSpace(device.OSVersion)
			if len(raw) >= 4 && strings.EqualFold(raw[:4], "ios ") {
				raw = strings.TrimSpace(raw[4:])
			}
			rest := ""
			if len(raw) > len(version[1]) {
				rest = raw[len(version[1]):]
			}
			device.OSVersion = "iOS " + strconv.Itoa(mapped) + rest
		}
	}
	return device
}
