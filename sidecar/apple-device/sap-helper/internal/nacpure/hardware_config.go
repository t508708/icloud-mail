// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import "bytes"

var toBinConstant = [4]byte{0x00, 0x03, 0x0b, 0x52}

// HardwareConfig holds the Mac hardware identifiers and pre-computed `_enc` blobs
// serialized into the NAC session buffer.
type HardwareConfig struct {
	ProductName     string
	OSBuildNumber   string
	PlatformSerial  string
	PlatformUUID    string
	RootDiskUUID    string
	BoardID         string
	MACAddress      []byte // exact 6 bytes
	ROM             []byte
	MLB             string
	SerialEnc       []byte
	PlatformUUIDEnc []byte
	RootDiskUUIDEnc []byte
	ROMEnc          []byte
	MLBEnc          []byte
}

// Validate checks that all required fields are present, MACAddress has exact length 6,
// and every serialized field fits within the u8 length-prefix grammar.
func (h *HardwareConfig) Validate() error {
	if h == nil {
		return newError("nac_hardware_incomplete", "hardware configuration is nil")
	}
	if h.ProductName == "" {
		return newError("nac_hardware_incomplete", "missing product name")
	}
	if h.OSBuildNumber == "" {
		return newError("nac_hardware_incomplete", "missing OS build number")
	}
	if h.PlatformSerial == "" {
		return newError("nac_hardware_incomplete", "missing platform serial")
	}
	if h.PlatformUUID == "" {
		return newError("nac_hardware_incomplete", "missing platform UUID")
	}
	if h.RootDiskUUID == "" {
		return newError("nac_hardware_incomplete", "missing root-disk UUID")
	}
	if h.BoardID == "" {
		return newError("nac_hardware_incomplete", "missing board ID")
	}
	if len(h.MACAddress) == 0 {
		return newError("nac_hardware_incomplete", "missing MAC address")
	}
	if len(h.MACAddress) != MACAddressBytes {
		return newError("nac_hardware_invalid_mac_length", "MAC address must be exactly 6 bytes")
	}
	if len(h.ROM) == 0 {
		return newError("nac_hardware_incomplete", "missing ROM")
	}
	if h.MLB == "" {
		return newError("nac_hardware_incomplete", "missing MLB")
	}
	if len(h.SerialEnc) == 0 {
		return newError("nac_hardware_incomplete", "missing serial_enc")
	}
	if len(h.PlatformUUIDEnc) == 0 {
		return newError("nac_hardware_incomplete", "missing platform_uuid_enc")
	}
	if len(h.RootDiskUUIDEnc) == 0 {
		return newError("nac_hardware_incomplete", "missing root_disk_uuid_enc")
	}
	if len(h.ROMEnc) == 0 {
		return newError("nac_hardware_incomplete", "missing rom_enc")
	}
	if len(h.MLBEnc) == 0 {
		return newError("nac_hardware_incomplete", "missing mlb_enc")
	}

	for _, s := range []string{
		h.ProductName,
		h.PlatformSerial,
		h.PlatformUUID,
		h.RootDiskUUID,
		h.BoardID,
		h.OSBuildNumber,
	} {
		if len(s)+1 > 0xff {
			return newError("nac_hardware_field_too_long", "string field exceeds u8 length prefix")
		}
	}
	for _, b := range [][]byte{
		h.SerialEnc,
		h.PlatformUUIDEnc,
		h.RootDiskUUIDEnc,
		h.ROM,
		h.ROMEnc,
		[]byte(h.MLB),
		h.MLBEnc,
	} {
		if len(b) > 0xff {
			return newError("nac_hardware_field_too_long", "binary item exceeds u8 length prefix")
		}
	}
	return nil
}

// ToBin serializes HardwareConfig according to the C56-c HardwareConfig::to_bin wire grammar.
func (h *HardwareConfig) ToBin() ([]byte, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	writeToBinStr(&buf, h.ProductName)
	buf.Write(h.MACAddress)
	writeToBinStr(&buf, h.PlatformSerial)
	writeToBinStr(&buf, h.PlatformUUID)
	writeToBinStr(&buf, h.RootDiskUUID)
	writeToBinStr(&buf, h.BoardID)
	writeToBinStr(&buf, h.OSBuildNumber)
	buf.Write(toBinConstant[:])
	writeToBinItem(&buf, h.SerialEnc)
	writeToBinItem(&buf, h.PlatformUUIDEnc)
	writeToBinItem(&buf, h.RootDiskUUIDEnc)
	writeToBinItem(&buf, h.ROM)
	writeToBinItem(&buf, h.ROMEnc)
	writeToBinItem(&buf, []byte(h.MLB))
	writeToBinItem(&buf, h.MLBEnc)
	return buf.Bytes(), nil
}

func writeToBinStr(buf *bytes.Buffer, s string) {
	buf.WriteByte(byte(len(s) + 1))
	buf.WriteString(s)
	buf.WriteByte(0)
}

func writeToBinItem(buf *bytes.Buffer, b []byte) {
	buf.WriteByte(byte(len(b)))
	buf.Write(b)
}
