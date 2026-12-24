// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"strings"
)

const (
	oabsRestrictedPrefix = "Salted__"
	oabsSaltLen          = 8
	oabsDerivedLen       = 32 + 16
	pbWireVarint         = 0
	pbWireI64            = 1
	pbWireLen            = 2
	pbWireI32            = 5
)

// OABSExport holds a decoded Mac-Hardware-Info OABS export payload.
type OABSExport struct {
	PreventSharing      bool
	MacOSProductVersion string
	ProtocolVersion     int64
	DeviceID            string
	ICloudHelperUA      string
	AOSKitVersion       string
	Hardware            HardwareConfig
}

// ParseOABS decodes base64 Mac-Hardware-Info export text (plain or OpenSSL Salted__ restricted
// mode). Whitespace and line breaks are ignored when decoding base64.
func ParseOABS(text string, activationCode string) (*OABSExport, error) {
	cleaned := stripBase64Whitespace(text)
	if cleaned == "" {
		return nil, newError("nac_oabs_invalid_base64", "export text is empty")
	}
	decoded, err := decodeOABSBase64(cleaned)
	if err != nil {
		return nil, newError("nac_oabs_invalid_base64", "export text is not valid base64")
	}
	if len(decoded) >= len(oabsRestrictedPrefix) && string(decoded[:len(oabsRestrictedPrefix)]) == oabsRestrictedPrefix {
		return parseOABSRestricted(decoded, activationCode)
	}
	return ParseOABSPayload(decoded)
}

// ParseOABSPayload parses raw OABS payload bytes (magic + flag + protobuf message).
func ParseOABSPayload(payload []byte) (*OABSExport, error) {
	if len(payload) < 5 {
		return nil, newError("nac_oabs_invalid_magic", "payload shorter than magic and flag header")
	}
	if string(payload[:4]) != OABSMagic {
		return nil, newError("nac_oabs_invalid_magic", "payload does not start with OABS magic")
	}
	flag := payload[4]
	if flag > 1 {
		return nil, newError("nac_oabs_invalid_flag", "payload flag byte must be 0 or 1")
	}

	fields, err := decodeProtobufFields(payload[5:])
	if err != nil {
		return nil, err
	}

	var (
		hasIdent bool
		identRaw []byte
		out      = &OABSExport{
			PreventSharing: flag == 1,
		}
	)
	for _, f := range fields {
		switch f.number {
		case 1:
			if f.wireType != pbWireLen {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 1 must be length-delimited")
			}
			identRaw = f.bytesVal
			hasIdent = true
		case 2:
			if f.wireType != pbWireLen {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 2 must be length-delimited")
			}
			out.MacOSProductVersion = string(f.bytesVal)
		case 3:
			if f.wireType != pbWireVarint {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 3 must be varint")
			}
			out.ProtocolVersion = int64(f.varintVal)
		case 4:
			if f.wireType != pbWireLen {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 4 must be length-delimited")
			}
			out.DeviceID = string(f.bytesVal)
		case 5:
			if f.wireType != pbWireLen {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 5 must be length-delimited")
			}
			out.ICloudHelperUA = string(f.bytesVal)
		case 6:
			if f.wireType != pbWireLen {
				return nil, newError("nac_oabs_invalid_protobuf", "outer field 6 must be length-delimited")
			}
			out.AOSKitVersion = string(f.bytesVal)
		}
	}
	if !hasIdent {
		return nil, newError("nac_oabs_missing_identifiers", "missing outer identifier message")
	}

	hw, err := parseOABSIdentifiers(identRaw)
	if err != nil {
		return nil, err
	}
	out.Hardware = hw
	return out, nil
}

func parseOABSRestricted(container []byte, activationCode string) (*OABSExport, error) {
	if activationCode == "" {
		return nil, newError("nac_oabs_code_required", "restricted container requires activation code")
	}
	headerLen := len(oabsRestrictedPrefix) + oabsSaltLen
	if len(container) < headerLen+aes.BlockSize {
		return nil, newError("nac_oabs_invalid_container", "restricted container too short")
	}
	ct := container[headerLen:]
	if len(ct)%aes.BlockSize != 0 {
		return nil, newError("nac_oabs_invalid_container", "restricted container ciphertext not block-aligned")
	}

	salt := container[len(oabsRestrictedPrefix):headerLen]
	derived := evpBytesToKeyMD5([]byte(activationCode), salt)
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return nil, newError("nac_oabs_decrypt_failed", "cipher initialization failed")
	}
	plain := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, derived[32:48]).CryptBlocks(plain, ct)

	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return nil, newError("nac_oabs_decrypt_failed", "wrong activation code or corrupt container")
	}
	exp, err := ParseOABSPayload(unpadded)
	if err != nil {
		if e, ok := err.(*Error); ok && e.Code == "nac_oabs_invalid_magic" {
			return nil, newError("nac_oabs_decrypt_failed", "wrong activation code or invalid decrypted payload")
		}
		return nil, err
	}
	return exp, nil
}

func evpBytesToKeyMD5(password, salt []byte) []byte {
	out := make([]byte, oabsDerivedLen)
	var prev []byte
	at := 0
	for at < oabsDerivedLen {
		h := md5.New()
		h.Write(prev)
		h.Write(password)
		h.Write(salt)
		sum := h.Sum(nil)
		chunk := len(sum)
		if rem := oabsDerivedLen - at; rem < chunk {
			chunk = rem
		}
		copy(out[at:at+chunk], sum[:chunk])
		prev = sum
		at += chunk
	}
	return out
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, newError("nac_oabs_decrypt_failed", "invalid padded length")
	}
	padLen := int(data[len(data)-1])
	if padLen < 1 || padLen > blockSize || padLen > len(data) {
		return nil, newError("nac_oabs_decrypt_failed", "invalid PKCS#7 padding")
	}
	var diff byte
	for i := len(data) - padLen; i < len(data); i++ {
		diff |= data[i] ^ byte(padLen)
	}
	if diff != 0 {
		return nil, newError("nac_oabs_decrypt_failed", "invalid PKCS#7 padding bytes")
	}
	return data[:len(data)-padLen], nil
}

func stripBase64Whitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func decodeOABSBase64(cleaned string) ([]byte, error) {
	if !strings.ContainsRune(cleaned, '=') && len(cleaned)%4 != 0 {
		return base64.RawStdEncoding.DecodeString(cleaned)
	}
	return base64.StdEncoding.DecodeString(cleaned)
}

func parseOABSIdentifiers(payload []byte) (HardwareConfig, error) {
	fields, err := decodeProtobufFields(payload)
	if err != nil {
		return HardwareConfig{}, err
	}
	var (
		hw        HardwareConfig
		hasSerial bool
		hasMLB    bool
		hasROM    bool
	)
	for _, f := range fields {
		switch f.number {
		case 1:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 1 must be length-delimited")
			}
			hw.ProductName = string(f.bytesVal)
		case 2:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 2 must be length-delimited")
			}
			hw.MACAddress = cloneBytes(f.bytesVal)
		case 3:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 3 must be length-delimited")
			}
			hw.PlatformSerial = string(f.bytesVal)
			hasSerial = true
		case 4:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 4 must be length-delimited")
			}
			hw.PlatformUUID = string(f.bytesVal)
		case 5:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 5 must be length-delimited")
			}
			hw.RootDiskUUID = string(f.bytesVal)
		case 6:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 6 must be length-delimited")
			}
			hw.BoardID = string(f.bytesVal)
		case 7:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 7 must be length-delimited")
			}
			hw.OSBuildNumber = string(f.bytesVal)
		case 8:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 8 must be length-delimited")
			}
			hw.SerialEnc = cloneBytes(f.bytesVal)
		case 9:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 9 must be length-delimited")
			}
			hw.PlatformUUIDEnc = cloneBytes(f.bytesVal)
		case 10:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 10 must be length-delimited")
			}
			hw.RootDiskUUIDEnc = cloneBytes(f.bytesVal)
		case 11:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 11 must be length-delimited")
			}
			hw.ROM = cloneBytes(f.bytesVal)
			hasROM = true
		case 12:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 12 must be length-delimited")
			}
			hw.ROMEnc = cloneBytes(f.bytesVal)
		case 13:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 13 must be length-delimited")
			}
			hw.MLB = string(f.bytesVal)
			hasMLB = true
		case 14:
			if f.wireType != pbWireLen {
				return HardwareConfig{}, newError("nac_oabs_invalid_protobuf", "identifier field 14 must be length-delimited")
			}
			hw.MLBEnc = cloneBytes(f.bytesVal)
		}
	}
	if !hasSerial {
		return HardwareConfig{}, newError("nac_oabs_missing_required_field", "missing identifier field 3 platform serial")
	}
	if !hasMLB {
		return HardwareConfig{}, newError("nac_oabs_missing_required_field", "missing identifier field 13 MLB")
	}
	if !hasROM {
		return HardwareConfig{}, newError("nac_oabs_missing_required_field", "missing identifier field 11 ROM")
	}
	return hw, nil
}

type pbField struct {
	number    uint64
	wireType  uint64
	varintVal uint64
	bytesVal  []byte
}

func decodeProtobufFields(b []byte) ([]pbField, error) {
	var fields []pbField
	pos := 0
	for pos < len(b) {
		tag, nextPos, err := readProtobufVarint(b, pos)
		if err != nil {
			return nil, err
		}
		pos = nextPos
		num := tag >> 3
		wireType := tag & 0x7
		if num == 0 {
			return nil, newError("nac_oabs_invalid_protobuf", "protobuf field number 0")
		}
		switch wireType {
		case pbWireVarint:
			val, nextPos, err := readProtobufVarint(b, pos)
			if err != nil {
				return nil, err
			}
			pos = nextPos
			fields = append(fields, pbField{number: num, wireType: wireType, varintVal: val})
		case pbWireI64:
			if len(b)-pos < 8 {
				return nil, newError("nac_oabs_invalid_protobuf", "truncated fixed64 field")
			}
			fields = append(fields, pbField{number: num, wireType: wireType, bytesVal: b[pos : pos+8]})
			pos += 8
		case pbWireLen:
			length, nextPos, err := readProtobufVarint(b, pos)
			if err != nil {
				return nil, err
			}
			pos = nextPos
			if length > uint64(len(b)-pos) {
				return nil, newError("nac_oabs_invalid_protobuf", "length-delimited field exceeds buffer")
			}
			n := int(length)
			fields = append(fields, pbField{number: num, wireType: wireType, bytesVal: b[pos : pos+n]})
			pos += n
		case pbWireI32:
			if len(b)-pos < 4 {
				return nil, newError("nac_oabs_invalid_protobuf", "truncated fixed32 field")
			}
			fields = append(fields, pbField{number: num, wireType: wireType, bytesVal: b[pos : pos+4]})
			pos += 4
		default:
			return nil, newError("nac_oabs_invalid_protobuf", "unsupported protobuf wire type")
		}
	}
	return fields, nil
}

func readProtobufVarint(b []byte, start int) (uint64, int, error) {
	var val uint64
	shift := uint(0)
	pos := start
	for {
		if pos >= len(b) {
			return 0, pos, newError("nac_oabs_invalid_protobuf", "truncated protobuf varint")
		}
		c := b[pos]
		if shift >= 64 || (shift == 63 && c > 1) {
			return 0, pos, newError("nac_oabs_invalid_protobuf", "protobuf varint overflow")
		}
		val |= uint64(c&0x7f) << shift
		pos++
		if c&0x80 == 0 {
			return val, pos, nil
		}
		shift += 7
	}
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
