// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func seedForModelKey(pearKey []byte) []byte {
	sbox := getPearTables().nacSbox
	var inv [256]byte
	for v := 0; v < 256; v++ {
		inv[sbox[v]] = byte(v)
	}
	out := make([]byte, 16)
	for i := 0; i < 16; i++ {
		out[i] = inv[pearKey[i]]
	}
	return out
}

func TestNacValidationMintMatchesModel(t *testing.T) {
	got, err := mintWithSig(
		mustHex(t, vecValMintCert),
		mustHex(t, vecValMintSess),
		mustHex(t, vecValMintPad),
		mustHex(t, vecValMintRand),
		mustHex(t, vecValMintSig),
	)
	if err != nil {
		t.Fatalf("mintWithSig failed: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecValMintExp), got) {
		t.Fatalf("mintWithSig mismatch")
	}
}

func TestNacValidationMintStampLayout(t *testing.T) {
	cert := lcgStream(51, CertChunkBytes)
	session := lcgStream(52, 250)
	pad := lcgStream(53, SessionScrambleTarget-250)
	rand16 := lcgStream(54, 16)
	sig16 := lcgStream(55, 16)

	stamp, err := mintWithSig(cert, session, pad, rand16, sig16)
	if err != nil {
		t.Fatalf("mintWithSig failed: %v", err)
	}
	if len(stamp) != StampBytes {
		t.Fatalf("want %d bytes, got %d", StampBytes, len(stamp))
	}
	if stamp[0] != 2 {
		t.Fatalf("want version byte 2, got %d", stamp[0])
	}
	if !bytes.Equal(rand16, stamp[1:17]) {
		t.Fatalf("rand16 layout mismatch")
	}
	if !bytes.Equal(sig16, stamp[17:33]) {
		t.Fatalf("sig16 layout mismatch")
	}
	if got := binary.BigEndian.Uint32(stamp[33:37]); got != 480 {
		t.Fatalf("want blob length 480, got %d", got)
	}
	if stamp[37] != 5 {
		t.Fatalf("want blob header byte 5, got %d", stamp[37])
	}
	if got := binary.BigEndian.Uint32(stamp[434:438]); got != CertChunkBytes {
		t.Fatalf("want cert length 79, got %d", got)
	}
	if !bytes.Equal(cert, stamp[438:517]) {
		t.Fatalf("cert chunk layout mismatch")
	}
}

func TestNacValidationMintFullE2EMatchesModel(t *testing.T) {
	stamp, err := MintRaw(
		mustHex(t, vecValE2ECert),
		mustHex(t, vecValE2ESess),
		mustHex(t, vecValE2EPad),
		mustHex(t, vecValE2ERand),
		mustHex(t, vecValE2EBody),
	)
	if err != nil {
		t.Fatalf("MintRaw failed: %v", err)
	}
	if len(stamp) != StampBytes {
		t.Fatalf("want %d bytes, got %d", StampBytes, len(stamp))
	}
	want := mustHex(t, vecValE2EExp)
	if !bytes.Equal(want[17:33], stamp[17:33]) {
		t.Fatalf("e2e signature mismatch:\n got=%x\nwant=%x", stamp[17:33], want[17:33])
	}
	if !bytes.Equal(want, stamp) {
		t.Fatalf("e2e full stamp mismatch")
	}
}

func TestNacValidationSboxMatchesLiveDraw(t *testing.T) {
	draw := mustHex(t, vecValSboxDraw)
	sbox := getPearTables().nacSbox
	got := make([]byte, 16)
	for i := 0; i < 16; i++ {
		got[i] = sbox[draw[i]]
	}
	if !bytes.Equal(mustHex(t, vecValSboxExp), got) {
		t.Fatalf("nacSbox mapping mismatch")
	}
}

func TestNacValidationEstablishKeysMatchesModel(t *testing.T) {
	pearKey := mustHex(t, vecValKEPearKey)
	sessionInfo := mustHex(t, vecValKESessionInfo)
	expected := mustHex(t, vecValKEExpected)

	est, err := EstablishKeys(sessionInfo, seedForModelKey(pearKey))
	if err != nil {
		t.Fatalf("EstablishKeys failed: %v", err)
	}
	if !bytes.Equal(expected, est.Payload) {
		t.Fatalf("EstablishKeys payload mismatch")
	}
	if len(est.Payload) != 592 {
		t.Fatalf("want 592 payload bytes, got %d", len(est.Payload))
	}
	if len(est.Trailing) != 85 {
		t.Fatalf("want 85 trailing bytes, got %d", len(est.Trailing))
	}
	if !bytes.Equal(sessionInfo[len(sessionInfo)-85:], est.Trailing) {
		t.Fatalf("EstablishKeys trailing mismatch")
	}
}

func TestNacValidationSignMatchesLiveVendoredSignature(t *testing.T) {
	sig16, err := nacSign(
		mustHex(t, vecValLiveSigBody576),
		mustHex(t, vecValLiveSigRand16),
		mustHex(t, vecValLiveSigBlob480),
	)
	if err != nil {
		t.Fatalf("nacSign live vector failed: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecValLiveSigExp16), sig16) {
		t.Fatalf("live vendored signature mismatch:\n got=%x\nwant=%s", sig16, vecValLiveSigExp16)
	}
}

func TestNacValidationMintReproducesLiveVendoredStamp(t *testing.T) {
	stamp, err := MintRaw(
		mustHex(t, vecValLiveMintCert79),
		mustHex(t, vecValLiveMintSession250),
		mustHex(t, vecValLiveMintRngPad130),
		mustHex(t, vecValLiveMintRand16),
		mustHex(t, vecValLiveMintBody576),
	)
	if err != nil {
		t.Fatalf("MintRaw live vector failed: %v", err)
	}
	if len(stamp) != StampBytes {
		t.Fatalf("want %d bytes, got %d", StampBytes, len(stamp))
	}
	if !bytes.Equal(mustHex(t, vecValLiveMintExpected), stamp) {
		t.Fatalf("live vendored stamp mismatch")
	}
}

func TestNacValidationMintPublicE2EWithHardwareConfig(t *testing.T) {
	// Reconstruct Established using live body576 at [2:578] and cert79 at trailing[0:79],
	// and verify Mint with a deterministic rng matches MintRaw byte-for-byte.
	body576 := mustHex(t, vecValLiveMintBody576)
	cert79 := mustHex(t, vecValLiveMintCert79)
	payload := make([]byte, Body576Offset+Body576Bytes+14)
	copy(payload[Body576Offset:], body576)
	trailing := make([]byte, CertChunkBytes+6)
	copy(trailing[:CertChunkBytes], cert79)
	est := &Established{Payload: payload, Trailing: trailing}

	hw := testValidHardwareConfig()
	sessionBin, err := hw.ToBin()
	if err != nil {
		t.Fatalf("ToBin failed: %v", err)
	}
	rngPad := lcgStream(99, SessionScrambleTarget-len(sessionBin))
	rand16 := lcgStream(100, 16)
	detRng := bytes.NewReader(append(append([]byte{}, rngPad...), rand16...))

	stamp, err := Mint(est, hw, detRng)
	if err != nil {
		t.Fatalf("Mint failed: %v", err)
	}
	want, err := MintRaw(cert79, sessionBin, rngPad, rand16, body576)
	if err != nil {
		t.Fatalf("MintRaw failed: %v", err)
	}
	if !bytes.Equal(want, stamp) {
		t.Fatalf("Mint deterministic output mismatch vs MintRaw")
	}

	// Default crypto/rand.Reader when rng == nil must also succeed and differ across calls.
	stampA, err := Mint(est, hw, nil)
	if err != nil {
		t.Fatalf("Mint default rng A failed: %v", err)
	}
	stampB, err := Mint(est, hw, nil)
	if err != nil {
		t.Fatalf("Mint default rng B failed: %v", err)
	}
	if len(stampA) != StampBytes || len(stampB) != StampBytes {
		t.Fatalf("unexpected stamp sizes: %d, %d", len(stampA), len(stampB))
	}
	if bytes.Equal(stampA, stampB) {
		t.Fatalf("two default-rng Mint calls should not collide")
	}

	// Also prove EstablishKeys -> Mint works end to end on the official EstablishKeys vector.
	estFromWire, err := EstablishKeys(mustHex(t, vecValKESessionInfo), seedForModelKey(mustHex(t, vecValKEPearKey)))
	if err != nil {
		t.Fatalf("EstablishKeys failed: %v", err)
	}
	stampWire, err := Mint(estFromWire, hw, nil)
	if err != nil {
		t.Fatalf("Mint from EstablishKeys output failed: %v", err)
	}
	if len(stampWire) != StampBytes || stampWire[0] != 0x02 {
		t.Fatalf("unexpected wire-derived stamp shape")
	}
}

func TestNacValidationErrorCases(t *testing.T) {
	// EstablishKeys validation
	if _, err := EstablishKeys(make([]byte, 64), make([]byte, 15)); err == nil {
		t.Fatalf("expected error for 15-byte seed")
	}
	if _, err := EstablishKeys(make([]byte, 20), make([]byte, 16)); err == nil {
		t.Fatalf("expected error for truncated header")
	}
	truncBody := make([]byte, 32)
	binary.BigEndian.PutUint32(truncBody[17:21], 64)
	if _, err := EstablishKeys(truncBody, make([]byte, 16)); err == nil {
		t.Fatalf("expected error when bodyLen exceeds buffer")
	}
	unalignedBody := make([]byte, 64)
	binary.BigEndian.PutUint32(unalignedBody[17:21], 17)
	if _, err := EstablishKeys(unalignedBody, make([]byte, 16)); err == nil {
		t.Fatalf("expected error when bodyLen not multiple of 16")
	}

	// Mint validation
	hw := testValidHardwareConfig()
	validEst := &Established{
		Payload:  make([]byte, Body576Offset+Body576Bytes),
		Trailing: make([]byte, CertChunkBytes),
	}
	if _, err := Mint(nil, hw, nil); err == nil {
		t.Fatalf("expected error for nil est")
	}
	if _, err := Mint(&Established{Payload: make([]byte, 577), Trailing: make([]byte, 79)}, hw, nil); err == nil {
		t.Fatalf("expected error for short payload")
	}
	if _, err := Mint(&Established{Payload: make([]byte, 578), Trailing: make([]byte, 78)}, hw, nil); err == nil {
		t.Fatalf("expected error for short trailing")
	}
	if _, err := Mint(validEst, nil, nil); err == nil {
		t.Fatalf("expected error for nil hw")
	}
	// Oversized sessionBin (> 380 bytes) must be rejected cleanly.
	hugeHW := testValidHardwareConfig()
	hugeHW.SerialEnc = make([]byte, 200)
	hugeHW.PlatformUUIDEnc = make([]byte, 200)
	if _, err := Mint(validEst, hugeHW, nil); err == nil {
		t.Fatalf("expected error when serialized HardwareConfig exceeds 380 bytes")
	}
	// Exhausted RNG must fail cleanly.
	if _, err := Mint(validEst, hw, bytes.NewReader(nil)); err == nil {
		t.Fatalf("expected error for EOF rng")
	}

	// MintRaw validation
	if _, err := MintRaw(make([]byte, 78), make([]byte, 10), make([]byte, 370), make([]byte, 16), make([]byte, 576)); err == nil {
		t.Fatalf("expected error for short cert79")
	}
	if _, err := MintRaw(make([]byte, 79), nil, make([]byte, 380), make([]byte, 16), make([]byte, 576)); err == nil {
		t.Fatalf("expected error for empty sessionBin")
	}
	if _, err := MintRaw(make([]byte, 79), make([]byte, 10), make([]byte, 369), make([]byte, 16), make([]byte, 576)); err == nil {
		t.Fatalf("expected error for mismatched sessionBin+rngPad")
	}
	if _, err := MintRaw(make([]byte, 79), make([]byte, 10), make([]byte, 370), make([]byte, 15), make([]byte, 576)); err == nil {
		t.Fatalf("expected error for short rand16")
	}
	if _, err := MintRaw(make([]byte, 79), make([]byte, 10), make([]byte, 370), make([]byte, 16), make([]byte, 575)); err == nil {
		t.Fatalf("expected error for short body576")
	}
}
