package srp

import (
	"bytes"
	"crypto/sha256"
	"math/big"
	"testing"
)

// TestSRP6a_FixedWidthZeroPadding_MSBZero verifies that when A, B, or the
// shared secret S has a leading zero byte (MSB == 0x00, ~0.78% probability
// across A and S), Client.PublicABytes, session key derivation, M1, and M2
// all use fixed 256-byte left zero-padded big-endian encodings.
func TestSRP6a_FixedWidthZeroPadding_MSBZero(t *testing.T) {
	params := NewParams()
	width := params.byteWidth()
	if width != 256 {
		t.Fatalf("expected 256-byte RFC 5054 2048-bit modulus, got %d", width)
	}

	// Deterministic small exponents that guarantee MSB == 0x00 for A and/or S.
	// Using a=10 gives A = 2^10 = 1024 (2 bytes, 254 leading zero bytes).
	a := big.NewInt(10)
	A := new(big.Int).Exp(params.G, a, params.N)
	if len(A.Bytes()) >= width {
		t.Fatalf("test vector A must be shorter than %d bytes, got %d", width, len(A.Bytes()))
	}

	salt := []byte("0123456789abcdef")
	x := params.DeriveX(salt, []byte("s3cr3t-password"))
	v := new(big.Int).Exp(params.G, x, params.N)
	k := computeK(params)

	// Find a server ephemeral b such that S = (A * v^u)^b mod N has MSB == 0x00
	// (len(S.Bytes()) < 256), while also verifying the independent case where B has MSB == 0x00.
	var foundB *big.Int
	var foundS *big.Int
	for bInt := int64(1); bInt <= 4096; bInt++ {
		b := big.NewInt(bInt)
		gb := new(big.Int).Exp(params.G, b, params.N)
		B := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(k, v), gb), params.N)
		if !isValidPublicKey(B, params.N) {
			continue
		}
		u := computeU(params, A, B)
		if u.Sign() == 0 {
			continue
		}
		vu := new(big.Int).Exp(v, u, params.N)
		av := new(big.Int).Mod(new(big.Int).Mul(A, vu), params.N)
		S := new(big.Int).Exp(av, b, params.N)
		if S.Sign() > 0 && len(S.Bytes()) < width {
			foundB = B
			foundS = S
			break
		}
	}
	if foundB == nil || foundS == nil {
		t.Fatal("failed to construct deterministic MSB==0x00 shared secret S vector")
	}

	client := &Client{
		params:   params,
		username: "user@example.com",
		a:        a,
		A:        A,
	}

	pubABytes := client.PublicABytes()
	if len(pubABytes) != width {
		t.Fatalf("PublicABytes len = %d, want %d", len(pubABytes), width)
	}
	if pubABytes[0] != 0x00 {
		t.Fatalf("expected leading 0x00 byte in PublicABytes, got 0x%02x", pubABytes[0])
	}

	m1, sessionKey, err := client.ProcessChallenge(x, salt, foundB)
	if err != nil {
		t.Fatalf("ProcessChallenge failed: %v", err)
	}

	// Independent server-side computation with strict 256-byte zero padding.
	paddedS := make([]byte, width)
	rawS := foundS.Bytes()
	copy(paddedS[width-len(rawS):], rawS)
	if paddedS[0] != 0x00 {
		t.Fatalf("expected leading 0x00 in padded S")
	}
	wantKeySum := sha256.Sum256(paddedS)
	if !bytes.Equal(sessionKey, wantKeySum[:]) {
		t.Fatalf("session key did not use 256B zero-padded S")
	}
	// Ensure unpadded S would have produced a different key (proving the bug existed).
	unpaddedKeySum := sha256.Sum256(rawS)
	if bytes.Equal(sessionKey, unpaddedKeySum[:]) {
		t.Fatalf("test vector failed to distinguish padded vs unpadded S")
	}

	wantM1 := calcM1(params, "user@example.com", salt, A, foundB, wantKeySum[:])
	if !bytes.Equal(m1, wantM1) {
		t.Fatalf("M1 mismatch for MSB==0x00 vector")
	}
	serverM2 := calcM2(params, A, m1, wantKeySum[:])
	if err := client.VerifyServer(serverM2); err != nil {
		t.Fatalf("VerifyServer failed for MSB==0x00 vector: %v", err)
	}

	// Also verify explicit MSB==0x00 server public key B (B = 4096).
	smallB := big.NewInt(4096)
	client2 := &Client{
		params:   params,
		username: "user@example.com",
		a:        big.NewInt(11),
		A:        new(big.Int).Exp(params.G, big.NewInt(11), params.N),
	}
	m1b, keyB, err := client2.ProcessChallenge(x, salt, smallB)
	if err != nil {
		t.Fatalf("ProcessChallenge with MSB==0x00 B failed: %v", err)
	}
	if len(m1b) != sha256.Size || len(keyB) != sha256.Size {
		t.Fatalf("unexpected proof/key lengths: %d / %d", len(m1b), len(keyB))
	}
	if err := client2.VerifyServer(calcM2(params, client2.PublicA(), m1b, keyB)); err != nil {
		t.Fatalf("VerifyServer with MSB==0x00 B failed: %v", err)
	}
}

func TestSRP6a_RejectsWeakB_EphemeralReuse_AndMutatedPublicA(t *testing.T) {
	params := NewParams()
	salt := []byte("0123456789abcdef")
	x := params.DeriveX(salt, []byte("pw"))

	weakBs := []*big.Int{
		big.NewInt(-1),
		big.NewInt(0),
		big.NewInt(1),
		new(big.Int).Sub(params.N, big.NewInt(1)),
		new(big.Int).Set(params.N),
		new(big.Int).Add(params.N, big.NewInt(1)),
		new(big.Int).Mul(params.N, big.NewInt(2)),
	}
	for i, weakB := range weakBs {
		c, err := NewClient(params, "user@example.com")
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		if _, _, err := c.ProcessChallenge(x, salt, weakB); err == nil {
			t.Fatalf("case %d: expected weak/out-of-range B to be rejected", i)
		}
	}

	// Verify PublicA returns an isolated copy (mutating caller copy cannot corrupt client).
	c, err := NewClient(params, "user@example.com")
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	origBytes := c.PublicABytes()
	if len(origBytes) != 256 {
		t.Fatalf("expected 256B PublicABytes, got %d", len(origBytes))
	}
	pubCopy := c.PublicA()
	pubCopy.SetInt64(0)
	if !bytes.Equal(c.PublicABytes(), origBytes) {
		t.Fatal("mutating PublicA() return value mutated internal client state")
	}

	// Verify ephemeral reuse is rejected even after a valid challenge.
	validB := new(big.Int).Exp(params.G, big.NewInt(42), params.N)
	if _, _, err := c.ProcessChallenge(x, salt, validB); err != nil {
		t.Fatalf("first ProcessChallenge failed: %v", err)
	}
	if _, _, err := c.ProcessChallenge(x, salt, validB); err == nil {
		t.Fatal("expected second ProcessChallenge on same Client to be rejected")
	}
}
