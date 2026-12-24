// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"crypto/rand"
	"encoding/binary"
	"io"
)

// Established holds the decrypted EstablishKeyResponse payload and verbatim trailing bytes
// produced by EstablishKeys.
type Established struct {
	Payload  []byte // decrypted EstablishKeyResponse wire (body576 = Payload[2:578])
	Trailing []byte // trailing bytes (cert79 = Trailing[0:79])
}

func validationBodyToBits(scrambled, cert79 []byte) ([]byte, error) {
	if len(scrambled) != 0x180 {
		return nil, newError("nac_mint_invalid_input", "scrambled body must be 384 bytes")
	}
	if len(cert79) != CertChunkBytes {
		return nil, newError("nac_mint_invalid_input", "cert chunk must be 79 bytes")
	}
	blob := make([]byte, 480)
	blob[0] = 0x05
	binary.BigEndian.PutUint32(blob[1:5], 1)
	binary.BigEndian.PutUint32(blob[5:9], 0x180)
	copy(blob[9:9+0x180], scrambled)
	binary.BigEndian.PutUint64(blob[9+0x180:17+0x180], CertChunkBytes)
	copy(blob[17+0x180:], cert79)
	return blob, nil
}

func validationDataToBits(rand16, sig16, blob []byte) ([]byte, error) {
	if len(rand16) != 16 || len(sig16) != 16 {
		return nil, newError("nac_mint_invalid_input", "rand16 and sig16 must be 16 bytes")
	}
	stamp := make([]byte, 37+len(blob))
	stamp[0] = 0x02
	copy(stamp[1:17], rand16)
	copy(stamp[17:33], sig16)
	binary.BigEndian.PutUint32(stamp[33:37], uint32(len(blob)))
	copy(stamp[37:], blob)
	return stamp, nil
}

func mintWithSig(cert79, sessionBin, rngPad, rand16, sig16 []byte) ([]byte, error) {
	scrambled, err := scrambleBody(sessionBin, rngPad)
	if err != nil {
		return nil, err
	}
	blob, err := validationBodyToBits(scrambled, cert79)
	if err != nil {
		return nil, err
	}
	return validationDataToBits(rand16, sig16, blob)
}

// EstablishKeys decrypts the EstablishResponse session-info payload using establishSeed16
// (returned by BuildRequestBlob / BuildRequestBlobWithKey) and separates its trailing bytes.
func EstablishKeys(sessionInfo []byte, establishSeed16 []byte) (*Established, error) {
	if len(establishSeed16) != 16 {
		return nil, newError("nac_establish_invalid_seed", "establish seed must be 16 bytes")
	}
	if len(sessionInfo) < 21 {
		return nil, newError("nac_establish_truncated_response", "session-info response shorter than header")
	}
	bodyLen := binary.BigEndian.Uint32(sessionInfo[17:21])
	if uint64(bodyLen) > uint64(len(sessionInfo)-21) {
		return nil, newError("nac_establish_truncated_body", "session-info body length exceeds buffer")
	}
	if bodyLen%16 != 0 {
		return nil, newError("nac_establish_invalid_body_len", "session-info body length must be a multiple of 16")
	}

	pt := getPearTables()
	var x16 [16]byte
	for i := 0; i < 16; i++ {
		x16[i] = pt.nacSbox[establishSeed16[i]]
	}
	rk, err := pearEstablishKey(x16[:])
	if err != nil {
		return nil, err
	}

	var iv [16]byte
	for i := 0; i < 16; i++ {
		iv[i] = pt.skey[sessionInfo[1+i]]
	}
	ct := make([]byte, int(bodyLen))
	for i := 0; i < int(bodyLen); i++ {
		ct[i] = pt.skey[sessionInfo[21+i]]
	}
	plain, err := pearDecryptCBC(ct, iv[:], rk)
	if err != nil {
		return nil, err
	}
	for i := range plain {
		plain[i] = pt.sdat[plain[i]]
	}

	tailStart := 21 + int(bodyLen)
	trailing := make([]byte, len(sessionInfo)-tailStart)
	copy(trailing, sessionInfo[tailStart:])

	return &Established{
		Payload:  plain,
		Trailing: trailing,
	}, nil
}

// MintRaw deterministically builds and signs the 517-byte NAC validation stamp from explicit
// components.
func MintRaw(cert79, sessionBin, rngPad, rand16, body576 []byte) ([]byte, error) {
	if len(cert79) != CertChunkBytes {
		return nil, newError("nac_mint_invalid_input", "cert79 must be 79 bytes")
	}
	if len(sessionBin) < 1 || len(sessionBin) > SessionScrambleTarget {
		return nil, newError("nac_mint_invalid_session_len", "sessionBin length out of range")
	}
	if len(sessionBin)+len(rngPad) != SessionScrambleTarget {
		return nil, newError("nac_mint_invalid_input", "sessionBin + rngPad length mismatch")
	}
	if len(rand16) != 16 {
		return nil, newError("nac_mint_invalid_input", "rand16 must be 16 bytes")
	}
	if len(body576) != Body576Bytes {
		return nil, newError("nac_mint_invalid_input", "body576 must be 576 bytes")
	}

	scrambled, err := scrambleBody(sessionBin, rngPad)
	if err != nil {
		return nil, err
	}
	blob, err := validationBodyToBits(scrambled, cert79)
	if err != nil {
		return nil, err
	}
	sig16, err := nacSign(body576, rand16, blob)
	if err != nil {
		return nil, err
	}
	return validationDataToBits(rand16, sig16, blob)
}

// Mint serializes hw, draws fresh rngPad and rand16 from rng (or crypto/rand.Reader when nil),
// and produces the 517-byte NAC validation stamp.
func Mint(est *Established, hw *HardwareConfig, rng io.Reader) ([]byte, error) {
	if est == nil {
		return nil, newError("nac_mint_invalid_established", "established state is nil")
	}
	if len(est.Payload) < Body576Offset+Body576Bytes {
		return nil, newError("nac_mint_invalid_established", "established payload too short for body576")
	}
	if len(est.Trailing) < CertChunkBytes {
		return nil, newError("nac_mint_invalid_established", "established trailing too short for cert79")
	}
	if hw == nil {
		return nil, newError("nac_mint_invalid_hardware", "hardware configuration is nil")
	}
	sessionBin, err := hw.ToBin()
	if err != nil {
		return nil, err
	}
	if len(sessionBin) == 0 || len(sessionBin) > SessionScrambleTarget {
		return nil, newError("nac_mint_invalid_session_len", "serialized hardware config exceeds scramble target")
	}

	if rng == nil {
		rng = rand.Reader
	}
	rngPad := make([]byte, SessionScrambleTarget-len(sessionBin))
	if len(rngPad) > 0 {
		if _, err := io.ReadFull(rng, rngPad); err != nil {
			return nil, newError("nac_mint_rng_failed", "failed to draw rngPad")
		}
	}
	rand16 := make([]byte, 16)
	if _, err := io.ReadFull(rng, rand16); err != nil {
		return nil, newError("nac_mint_rng_failed", "failed to draw rand16")
	}

	cert79 := est.Trailing[:CertChunkBytes]
	body576 := est.Payload[Body576Offset : Body576Offset+Body576Bytes]
	return MintRaw(cert79, sessionBin, rngPad, rand16, body576)
}
