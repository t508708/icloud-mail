// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"testing"
	"time"
)

type fixedDrawQueue struct {
	t      *testing.T
	values [][]byte
	drawn  [][]byte
}

func (q *fixedDrawQueue) next(n int) ([]byte, error) {
	if len(q.values) == 0 {
		q.t.Fatalf("fixedDrawQueue exhausted requesting %d bytes", n)
	}
	v := q.values[0]
	q.values = q.values[1:]
	if len(v) != n {
		q.t.Fatalf("draw size mismatch: want %d, got %d", n, len(v))
	}
	q.drawn = append(q.drawn, v)
	return v, nil
}

func generateTestRSA2048(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey failed: %v", err)
	}
	return priv
}

func makeSelfSignedRSACertDER(t *testing.T, priv *rsa.PrivateKey) []byte {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "nacpure-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("x509.CreateCertificate failed: %v", err)
	}
	return der
}

func TestNacRequestBlobShape(t *testing.T) {
	priv := generateTestRSA2048(t)
	hmacKey20 := make([]byte, 20)
	for i := range hmacKey20 {
		hmacKey20[i] = byte(i)
	}
	innerKey16 := make([]byte, 16)
	for i := range innerKey16 {
		innerKey16[i] = byte(i + 1)
	}
	slot16 := make([]byte, 16)
	for i := range slot16 {
		slot16[i] = byte(i + 2)
	}
	pearKey16 := make([]byte, 16)
	for i := range pearKey16 {
		pearKey16[i] = byte(i*17 + 3)
	}

	q := &fixedDrawQueue{t: t, values: [][]byte{hmacKey20, innerKey16, slot16}}
	blob, seed16, err := buildRequestBlobDeterministic(&priv.PublicKey, pearKey16, q.next, rand.Reader)
	if err != nil {
		t.Fatalf("buildRequestBlobDeterministic failed: %v", err)
	}
	if len(blob) != RequestBlobBytes {
		t.Fatalf("want %d bytes, got %d", RequestBlobBytes, len(blob))
	}
	if !bytes.Equal(seed16, innerKey16) {
		t.Fatalf("establishSeed16 mismatch")
	}
	if !bytes.Equal(requestBlobHeader[:], blob[0:10]) {
		t.Fatalf("header mismatch")
	}
	if !bytes.Equal(slot16, blob[266:282]) {
		t.Fatalf("slot16 mismatch")
	}
	if !bytes.Equal([]byte{0, 0, 0, 0x20}, blob[282:286]) {
		t.Fatalf("field32 length marker mismatch")
	}

	// OAEP decrypt round-trip: plaintext is pearKey16 || hmacKey20.
	plain, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, priv, blob[10:266], nil)
	if err != nil {
		t.Fatalf("rsa.DecryptOAEP failed: %v", err)
	}
	if len(plain) != 36 {
		t.Fatalf("want 36 OAEP plaintext bytes, got %d", len(plain))
	}
	if !bytes.Equal(pearKey16, plain[0:16]) {
		t.Fatalf("OAEP pearKey16 mismatch")
	}
	if !bytes.Equal(hmacKey20, plain[16:36]) {
		t.Fatalf("OAEP hmacKey20 mismatch")
	}

	// Tail is HMAC-SHA1(hmacKey20, field32).
	mac := hmac.New(sha1.New, hmacKey20)
	mac.Write(blob[286:318])
	if !bytes.Equal(mac.Sum(nil), blob[318:338]) {
		t.Fatalf("HMAC-SHA1 tail mismatch")
	}
}

func TestNacRequestBlobField32IsMappedEncryptedPayload(t *testing.T) {
	priv := generateTestRSA2048(t)
	hmacKey20 := make([]byte, 20)
	for i := range hmacKey20 {
		hmacKey20[i] = byte(0x40 + i)
	}
	innerKey16 := make([]byte, 16)
	for i := range innerKey16 {
		innerKey16[i] = byte(0x50 + i)
	}
	slot16 := make([]byte, 16)
	for i := range slot16 {
		slot16[i] = byte(0x60 + i)
	}
	pearKey16 := make([]byte, 16)
	for i := range pearKey16 {
		pearKey16[i] = byte(i*17 + 3)
	}

	q := &fixedDrawQueue{t: t, values: [][]byte{hmacKey20, innerKey16, slot16}}
	blob, _, err := buildRequestBlobDeterministic(&priv.PublicKey, pearKey16, q.next, rand.Reader)
	if err != nil {
		t.Fatalf("buildRequestBlobDeterministic failed: %v", err)
	}

	pt := getPearTables()
	var fieldInv [256]byte
	for i := 0; i < 256; i++ {
		fieldInv[pt.blobFieldMap[i]] = byte(i)
	}
	iv16 := make([]byte, 16)
	for i := 0; i < 16; i++ {
		iv16[i] = fieldInv[slot16[i]]
	}
	plain32 := make([]byte, 32)
	plain32[0] = 0x02
	plain32[4] = 0x01
	copy(plain32[5:], innerKey16)
	mappedPlain := make([]byte, 32)
	for i := 0; i < 32; i++ {
		mappedPlain[i] = pt.blobPayloadMap[plain32[i]]
	}
	rk, err := pearInitKey(pearKey16)
	if err != nil {
		t.Fatalf("pearInitKey failed: %v", err)
	}
	enc32, err := pearEncryptCBC(mappedPlain, iv16, rk)
	if err != nil {
		t.Fatalf("pearEncryptCBC failed: %v", err)
	}
	field32 := make([]byte, 32)
	for i := 0; i < 32; i++ {
		field32[i] = pt.blobFieldMap[enc32[i]]
	}
	if !bytes.Equal(field32, blob[286:318]) {
		t.Fatalf("field32 mismatch")
	}
}

func TestNacRequestBlobC56JReplayVector(t *testing.T) {
	priv := generateTestRSA2048(t)
	pearKey16 := mustHex(t, vecC56JPearKey16)
	hmacKey20 := mustHex(t, vecC56JHmacKey20)
	innerKey16 := mustHex(t, vecC56JInnerKey16)
	slot16 := mustHex(t, vecC56JSlot16)
	expectField32 := mustHex(t, vecC56JField32)
	expectHMAC := mustHex(t, vecC56JHmac)

	q := &fixedDrawQueue{t: t, values: [][]byte{hmacKey20, innerKey16, slot16}}
	blob, seed16, err := buildRequestBlobDeterministic(&priv.PublicKey, pearKey16, q.next, rand.Reader)
	if err != nil {
		t.Fatalf("buildRequestBlobDeterministic failed: %v", err)
	}
	if len(blob) != RequestBlobBytes {
		t.Fatalf("want %d bytes, got %d", RequestBlobBytes, len(blob))
	}
	if !bytes.Equal(seed16, innerKey16) {
		t.Fatalf("seed16 mismatch")
	}
	if !bytes.Equal(requestBlobHeader[:], blob[0:10]) {
		t.Fatalf("header mismatch")
	}
	if !bytes.Equal(slot16, blob[266:282]) {
		t.Fatalf("slot16 mismatch")
	}
	if !bytes.Equal(expectField32, blob[286:318]) {
		t.Fatalf("field32 mismatch")
	}
	if !bytes.Equal(expectHMAC, blob[318:338]) {
		t.Fatalf("hmac mismatch")
	}
}

func TestNacRequestBlobRejectsWrongPearKeySize(t *testing.T) {
	priv := generateTestRSA2048(t)
	if _, _, err := BuildRequestBlobWithKey(&priv.PublicKey, make([]byte, 15), rand.Reader); err == nil {
		t.Fatalf("expected error for 15-byte pearKey16")
	}
	if _, _, err := BuildRequestBlobWithKey(&priv.PublicKey, make([]byte, 17), rand.Reader); err == nil {
		t.Fatalf("expected error for 17-byte pearKey16")
	}
}

func TestNacRequestBlobPublicBuildIsRandomizedAndWellFormed(t *testing.T) {
	priv := generateTestRSA2048(t)
	pearKey16 := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, pearKey16); err != nil {
		t.Fatalf("rand failed: %v", err)
	}
	blob1, seed1, err := BuildRequestBlobWithKey(&priv.PublicKey, pearKey16, nil)
	if err != nil {
		t.Fatalf("BuildRequestBlobWithKey 1 failed: %v", err)
	}
	blob2, seed2, err := BuildRequestBlobWithKey(&priv.PublicKey, pearKey16, nil)
	if err != nil {
		t.Fatalf("BuildRequestBlobWithKey 2 failed: %v", err)
	}
	if len(blob1) != RequestBlobBytes || len(blob2) != RequestBlobBytes {
		t.Fatalf("unexpected blob sizes: %d, %d", len(blob1), len(blob2))
	}
	if len(seed1) != 16 || len(seed2) != 16 {
		t.Fatalf("unexpected seed sizes: %d, %d", len(seed1), len(seed2))
	}
	if !bytes.Equal(requestBlobHeader[:], blob1[0:10]) {
		t.Fatalf("header mismatch")
	}
	if bytes.Equal(blob1, blob2) {
		t.Fatalf("two fresh builds must produce distinct randomized blobs")
	}
	if bytes.Equal(seed1, seed2) {
		t.Fatalf("two fresh builds must produce distinct establish seeds")
	}
}

func TestBuildRequestBlobWithDERCertAndDefaults(t *testing.T) {
	priv := generateTestRSA2048(t)
	der := makeSelfSignedRSACertDER(t, priv)

	// pearKey16 == nil and rng == nil must draw both pearKey16 and inner fields securely.
	blob, seed16, err := BuildRequestBlob(der, nil, nil)
	if err != nil {
		t.Fatalf("BuildRequestBlob failed: %v", err)
	}
	if len(blob) != RequestBlobBytes {
		t.Fatalf("want %d bytes, got %d", RequestBlobBytes, len(blob))
	}
	if len(seed16) != 16 {
		t.Fatalf("want 16-byte seed, got %d", len(seed16))
	}

	// Verify OAEP decrypts cleanly and HMAC matches field32.
	plain, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, priv, blob[10:266], nil)
	if err != nil {
		t.Fatalf("OAEP decrypt failed: %v", err)
	}
	if len(plain) != 36 {
		t.Fatalf("want 36 bytes, got %d", len(plain))
	}
	pearKey16 := plain[0:16]
	hmacKey20 := plain[16:36]
	mac := hmac.New(sha1.New, hmacKey20)
	mac.Write(blob[286:318])
	if !bytes.Equal(mac.Sum(nil), blob[318:338]) {
		t.Fatalf("HMAC mismatch for BuildRequestBlob")
	}

	// Re-encrypt plain32 using returned seed16 and recovered pearKey16 to prove seed16 == plain32[5:21].
	pt := getPearTables()
	iv16 := make([]byte, 16)
	for i := 0; i < 16; i++ {
		iv16[i] = pt.blobFieldInv[blob[266+i]]
	}
	plain32 := make([]byte, 32)
	plain32[0] = 0x02
	plain32[4] = 0x01
	copy(plain32[5:], seed16)
	mapped := make([]byte, 32)
	for i := 0; i < 32; i++ {
		mapped[i] = pt.blobPayloadMap[plain32[i]]
	}
	rk, err := pearInitKey(pearKey16)
	if err != nil {
		t.Fatalf("pearInitKey failed: %v", err)
	}
	enc32, err := pearEncryptCBC(mapped, iv16, rk)
	if err != nil {
		t.Fatalf("pearEncryptCBC failed: %v", err)
	}
	field32 := make([]byte, 32)
	for i := 0; i < 32; i++ {
		field32[i] = pt.blobFieldMap[enc32[i]]
	}
	if !bytes.Equal(field32, blob[286:318]) {
		t.Fatalf("returned establishSeed16 does not match encrypted field32 payload")
	}
}

func TestBuildRequestBlobErrorCases(t *testing.T) {
	if _, _, err := BuildRequestBlob(nil, nil, nil); err == nil {
		t.Fatalf("expected error for empty DER")
	}
	if _, _, err := BuildRequestBlob([]byte("not-a-cert"), nil, nil); err == nil {
		t.Fatalf("expected error for corrupt DER")
	}
	if _, _, err := BuildRequestBlobWithKey(nil, nil, nil); err == nil {
		t.Fatalf("expected error for nil RSA key")
	}

	// Non-RSA certificate (ECDSA) must be rejected.
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey failed: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "ecdsa-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	ecDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &ecPriv.PublicKey, ecPriv)
	if err != nil {
		t.Fatalf("CreateCertificate ECDSA failed: %v", err)
	}
	if _, _, err := BuildRequestBlob(ecDER, nil, nil); err == nil {
		t.Fatalf("expected error for ECDSA cert")
	}

	// RSA-1024 key must be rejected (requires RSA-2048).
	rsa1024, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("rsa 1024 keygen failed: %v", err)
	}
	if _, _, err := BuildRequestBlobWithKey(&rsa1024.PublicKey, nil, nil); err == nil {
		t.Fatalf("expected error for RSA-1024 key")
	}

	// Exhausted RNG must return error cleanly.
	rsa2048 := generateTestRSA2048(t)
	if _, _, err := BuildRequestBlobWithKey(&rsa2048.PublicKey, nil, bytes.NewReader(nil)); err == nil {
		t.Fatalf("expected error for EOF rng")
	}
}

func TestBuildRequestBlobWithAppleCertChainContainer(t *testing.T) {
	caPriv := generateTestRSA2048(t)
	leafPriv := generateTestRSA2048(t)

	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(10),
		Subject:               pkix.Name{CommonName: "Test Apple System Integration CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatalf("create CA cert failed: %v", err)
	}
	caParsed, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA cert failed: %v", err)
	}

	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(11),
		Subject:               pkix.Name{CommonName: "Test DRM Technologies A01"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caParsed, &leafPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatalf("create leaf cert failed: %v", err)
	}

	packChain := func(certs ...[]byte) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x01)
		buf.WriteByte(byte(len(certs)))
		for _, c := range certs {
			var ln [4]byte
			ln[0] = byte(len(c) >> 24)
			ln[1] = byte(len(c) >> 16)
			ln[2] = byte(len(c) >> 8)
			ln[3] = byte(len(c))
			buf.Write(ln[:])
			buf.Write(c)
		}
		return buf.Bytes()
	}

	// Both [CA, Leaf] (live cert-1.0.plist order) and [Leaf, CA] must select the leaf key.
	for _, tc := range []struct {
		name  string
		chain []byte
	}{
		{"ca_then_leaf", packChain(caDER, leafDER)},
		{"leaf_then_ca", packChain(leafDER, caDER)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blob, _, err := BuildRequestBlob(tc.chain, nil, nil)
			if err != nil {
				t.Fatalf("BuildRequestBlob(%s) failed: %v", tc.name, err)
			}
			// Must decrypt with leafPriv (NOT caPriv).
			plain, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, leafPriv, blob[10:266], nil)
			if err != nil {
				t.Fatalf("OAEP did not encrypt to leaf key (%s): %v", tc.name, err)
			}
			if len(plain) != 36 {
				t.Fatalf("unexpected OAEP plaintext length: %d", len(plain))
			}
		})
	}

	// Trailing garbage or forged leaf signature must be rejected.
	withGarbage := append(packChain(caDER, leafDER), 0x00)
	if _, _, err := BuildRequestBlob(withGarbage, nil, nil); err == nil {
		t.Fatalf("expected error for chain with trailing garbage")
	}
	otherPriv := generateTestRSA2048(t)
	unrelatedLeafDER := makeSelfSignedRSACertDER(t, otherPriv)
	if _, _, err := BuildRequestBlob(packChain(caDER, unrelatedLeafDER), nil, nil); err == nil {
		t.Fatalf("expected error for leaf not signed by accompanying CA")
	}

	// Legacy SHA1WithRSA leaf (matching Apple's 2011 cert-1.0.plist "DRM Technologies A01") must verify and succeed.
	sha1LeafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(12),
		Subject:               pkix.Name{CommonName: "Test Legacy DRM SHA1 Leaf"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  false,
		SignatureAlgorithm:    x509.SHA1WithRSA,
	}
	sha1LeafDER, err := x509.CreateCertificate(rand.Reader, sha1LeafTmpl, caParsed, &leafPriv.PublicKey, caPriv)
	if err != nil {
		t.Fatalf("create SHA1WithRSA leaf cert failed: %v", err)
	}
	blobSHA1, _, err := BuildRequestBlob(packChain(caDER, sha1LeafDER), nil, nil)
	if err != nil {
		t.Fatalf("BuildRequestBlob(SHA1WithRSA chain) failed: %v", err)
	}
	if _, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, leafPriv, blobSHA1[10:266], nil); err != nil {
		t.Fatalf("OAEP decrypt for SHA1WithRSA leaf failed: %v", err)
	}
}

func TestValidateCertChainThreeLevelAndRejectTampered(t *testing.T) {
	rootPriv := generateTestRSA2048(t)
	interPriv := generateTestRSA2048(t)
	leafPriv := generateTestRSA2048(t)
	roguePriv := generateTestRSA2048(t)

	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(100),
		Subject:               pkix.Name{CommonName: "Test NAC Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootPriv.PublicKey, rootPriv)
	if err != nil {
		t.Fatalf("create root cert: %v", err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatalf("parse root cert: %v", err)
	}

	interTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(101),
		Subject:               pkix.Name{CommonName: "Test NAC Intermediate CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	interDER, err := x509.CreateCertificate(rand.Reader, interTmpl, rootCert, &interPriv.PublicKey, rootPriv)
	if err != nil {
		t.Fatalf("create intermediate cert: %v", err)
	}
	interCert, err := x509.ParseCertificate(interDER)
	if err != nil {
		t.Fatalf("parse intermediate cert: %v", err)
	}

	leafTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(102),
		Subject:               pkix.Name{CommonName: "Test NAC Leaf"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, interCert, &leafPriv.PublicKey, interPriv)
	if err != nil {
		t.Fatalf("create leaf cert: %v", err)
	}

	rogueRootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &roguePriv.PublicKey, roguePriv)
	if err != nil {
		t.Fatalf("create rogue root cert: %v", err)
	}
	rogueRootCert, err := x509.ParseCertificate(rogueRootDER)
	if err != nil {
		t.Fatalf("parse rogue root cert: %v", err)
	}
	rogueInterDER, err := x509.CreateCertificate(rand.Reader, interTmpl, rogueRootCert, &interPriv.PublicKey, roguePriv)
	if err != nil {
		t.Fatalf("create rogue intermediate cert: %v", err)
	}
	leaf2DER, err := x509.CreateCertificate(rand.Reader, leafTmpl, interCert, &roguePriv.PublicKey, interPriv)
	if err != nil {
		t.Fatalf("create second leaf cert: %v", err)
	}

	packChain := func(certs ...[]byte) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x01)
		buf.WriteByte(byte(len(certs)))
		for _, c := range certs {
			var ln [4]byte
			ln[0] = byte(len(c) >> 24)
			ln[1] = byte(len(c) >> 16)
			ln[2] = byte(len(c) >> 8)
			ln[3] = byte(len(c))
			buf.Write(ln[:])
			buf.Write(c)
		}
		return buf.Bytes()
	}

	// Valid 3-level chain passes both ValidateCertChain and BuildRequestBlob.
	validThree := packChain(rootDER, interDER, leafDER)
	if err := ValidateCertChain(validThree); err != nil {
		t.Fatalf("expected valid 3-level chain to pass, got %v", err)
	}
	if err := ValidateCertChain(packChain(leafDER, interDER, rootDER)); err != nil {
		t.Fatalf("expected leaf-first 3-level chain to pass, got %v", err)
	}

	// Tampered intermediate (signed by rogue key instead of root) must be rejected.
	if err := ValidateCertChain(packChain(rootDER, rogueInterDER, leafDER)); err == nil {
		t.Fatal("expected forged intermediate cert to be rejected")
	}
	// Extraneous unlinked cert in container must be rejected.
	if err := ValidateCertChain(packChain(rootDER, interDER, leafDER, rogueRootDER)); err == nil {
		t.Fatal("expected extraneous unlinked cert in chain to be rejected")
	}
	// Multiple leaf certs in container must be rejected.
	if err := ValidateCertChain(packChain(rootDER, interDER, leafDER, leaf2DER)); err == nil {
		t.Fatal("expected multiple leaf certs in chain to be rejected")
	}
	// Broken chain (root + leaf without intermediate) must be rejected.
	if err := ValidateCertChain(packChain(rootDER, leafDER)); err == nil {
		t.Fatal("expected broken chain missing intermediate to be rejected")
	}
	// CA-only container without leaf must be rejected.
	if err := ValidateCertChain(packChain(rootDER, interDER)); err == nil {
		t.Fatal("expected CA-only chain without leaf to be rejected")
	}
}
