// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/binary"
	"io"
)

var requestBlobHeader = [10]byte{
	0x01, 0x08, 0x4b, 0x2c, 0x91, 0x48, 0x1d, 0x9b, 0x7d, 0xa0,
}

const (
	requestBlobW16Offset = 5
	pearKey16Bytes       = 16
	rsa2048CipherBytes   = 256
)

// BuildRequestBlob builds the 338-byte session-info-request blob using either a single
// X.509 DER certificate or Apple's step-1 cert-1.0.plist binary certificate chain container
// (0x01 || count || [u32be len || der]...) containing an RSA-2048 leaf public key.
// If rng is nil, crypto/rand.Reader is used. If pearKey16 is nil, 16 random bytes are drawn from rng.
func BuildRequestBlob(certDER []byte, pearKey16 []byte, rng io.Reader) (blob []byte, establishSeed16 []byte, err error) {
	if len(certDER) == 0 {
		return nil, nil, newError("nac_request_invalid_cert", "certificate DER is empty")
	}
	cert, err := parseValidationLeafCert(certDER)
	if err != nil {
		return nil, nil, err
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, nil, newError("nac_request_invalid_rsa_key", "certificate public key is not RSA")
	}
	return BuildRequestBlobWithKey(pub, pearKey16, rng)
}

// ValidateCertChain verifies that raw is a valid X.509 RSA-2048 validation certificate
// or a complete, verified Apple step-1 cert-1.0.plist certificate chain container.
func ValidateCertChain(raw []byte) error {
	if len(raw) == 0 {
		return newError("nac_request_invalid_cert", "certificate DER is empty")
	}
	cert, err := parseValidationLeafCert(raw)
	if err != nil {
		return err
	}
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || pub == nil || pub.N == nil || pub.Size() != rsa2048CipherBytes {
		return newError("nac_request_invalid_rsa_key", "certificate public key must be RSA-2048")
	}
	return nil
}

// parseValidationLeafCert accepts either a raw single X.509 DER certificate or Apple's
// step-1 cert-1.0.plist wire container: version(u8=1) || count(u8>=1) || (len(u32be) || der)*.
// For multi-cert chains, it requires a unique non-CA leaf certificate and verifies every
// signature hop up the chain with no disconnected or extra unverified certificates.
func parseValidationLeafCert(raw []byte) (*x509.Certificate, error) {
	if cert, err := x509.ParseCertificate(raw); err == nil {
		return cert, nil
	}
	if len(raw) < 6 || raw[0] != 0x01 || raw[1] == 0 {
		return nil, newError("nac_request_invalid_cert", "failed to parse X.509 certificate")
	}
	count := int(raw[1])
	if count > 16 {
		return nil, newError("nac_request_invalid_cert", "certificate chain exceeds maximum depth")
	}
	pos := 2
	certs := make([]*x509.Certificate, 0, count)
	for i := 0; i < count; i++ {
		if pos+4 > len(raw) {
			return nil, newError("nac_request_invalid_cert", "certificate chain length truncated")
		}
		certLen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
		pos += 4
		if certLen <= 0 || pos+certLen > len(raw) {
			return nil, newError("nac_request_invalid_cert", "certificate chain entry truncated")
		}
		cert, err := x509.ParseCertificate(raw[pos : pos+certLen])
		if err != nil {
			return nil, newError("nac_request_invalid_cert", "failed to parse X.509 certificate in chain")
		}
		certs = append(certs, cert)
		pos += certLen
	}
	if pos != len(raw) || len(certs) == 0 {
		return nil, newError("nac_request_invalid_cert", "certificate chain has trailing data")
	}
	if len(certs) == 1 {
		return certs[0], nil
	}

	leafIdx := -1
	for i, c := range certs {
		if !c.IsCA {
			if leafIdx >= 0 {
				return nil, newError("nac_request_invalid_cert", "certificate chain contains multiple leaf certificates")
			}
			leafIdx = i
		}
	}
	if leafIdx < 0 {
		return nil, newError("nac_request_invalid_cert", "certificate chain missing non-CA leaf certificate")
	}

	used := make([]bool, len(certs))
	used[leafIdx] = true
	usedCount := 1
	cur := certs[leafIdx]

	for usedCount < len(certs) {
		parentIdx := -1
		for i, cand := range certs {
			if used[i] || !cand.IsCA {
				continue
			}
			if !bytes.Equal(cur.RawIssuer, cand.RawSubject) {
				continue
			}
			if err := verifyValidationLeafSignature(cur, cand); err == nil {
				parentIdx = i
				break
			}
		}
		if parentIdx < 0 {
			return nil, newError("nac_request_invalid_cert", "certificate chain signature verification failed")
		}
		used[parentIdx] = true
		usedCount++
		cur = certs[parentIdx]
	}

	if bytes.Equal(cur.RawIssuer, cur.RawSubject) {
		if err := verifyValidationLeafSignature(cur, cur); err != nil {
			return nil, newError("nac_request_invalid_cert", "root certificate self-signature verification failed")
		}
	}

	return certs[leafIdx], nil
}

// verifyValidationLeafSignature verifies leaf against ca, including Apple's legacy 2011
// SHA1WithRSA cert-1.0.plist leaf ("CN=DRM Technologies A01") which Go's x509 rejects by default.
func verifyValidationLeafSignature(leaf, ca *x509.Certificate) error {
	if !bytes.Equal(leaf.RawIssuer, ca.RawSubject) {
		return newError("nac_request_invalid_cert", "leaf issuer does not match CA subject")
	}
	if leaf.SignatureAlgorithm == x509.SHA1WithRSA {
		caPub, ok := ca.PublicKey.(*rsa.PublicKey)
		if !ok {
			return newError("nac_request_invalid_cert", "CA public key is not RSA")
		}
		sum := sha1.Sum(leaf.RawTBSCertificate)
		return rsa.VerifyPKCS1v15(caPub, crypto.SHA1, sum[:], leaf.Signature)
	}
	return leaf.CheckSignatureFrom(ca)
}

// BuildRequestBlobWithKey builds the 338-byte session-info-request blob using an RSA-2048
// public key. If rng is nil, crypto/rand.Reader is used. If pearKey16 is nil, 16 random bytes
// are drawn from rng.
func BuildRequestBlobWithKey(pub *rsa.PublicKey, pearKey16 []byte, rng io.Reader) (blob []byte, establishSeed16 []byte, err error) {
	if rng == nil {
		rng = rand.Reader
	}
	if pearKey16 == nil {
		pearKey16 = make([]byte, pearKey16Bytes)
		if _, err := io.ReadFull(rng, pearKey16); err != nil {
			return nil, nil, newError("nac_request_rng_failed", "failed to draw pearKey16")
		}
	}
	draw := func(n int) ([]byte, error) {
		b := make([]byte, n)
		if _, err := io.ReadFull(rng, b); err != nil {
			return nil, newError("nac_request_rng_failed", "failed to read random bytes")
		}
		return b, nil
	}
	return buildRequestBlobDeterministic(pub, pearKey16, draw, rng)
}

func buildRequestBlobDeterministic(
	pub *rsa.PublicKey,
	pearKey16 []byte,
	draw func(int) ([]byte, error),
	oaepRng io.Reader,
) ([]byte, []byte, error) {
	if pub == nil || pub.N == nil || pub.Size() != rsa2048CipherBytes {
		return nil, nil, newError("nac_request_invalid_rsa_key", "public key must be RSA-2048")
	}
	if len(pearKey16) != pearKey16Bytes {
		return nil, nil, newError("nac_request_invalid_pear_key", "pearKey16 must be 16 bytes")
	}
	if oaepRng == nil {
		oaepRng = rand.Reader
	}

	hmacKey20, err := draw(20)
	if err != nil {
		return nil, nil, err
	}
	if len(hmacKey20) != 20 {
		return nil, nil, newError("nac_request_rng_failed", "invalid hmacKey20 length")
	}
	innerKey16, err := draw(16)
	if err != nil {
		return nil, nil, err
	}
	if len(innerKey16) != 16 {
		return nil, nil, newError("nac_request_rng_failed", "invalid innerKey16 length")
	}
	slot16, err := draw(16)
	if err != nil {
		return nil, nil, err
	}
	if len(slot16) != 16 {
		return nil, nil, newError("nac_request_rng_failed", "invalid slot16 length")
	}

	pt := getPearTables()
	var iv16 [16]byte
	for i := 0; i < 16; i++ {
		iv16[i] = pt.blobFieldInv[slot16[i]]
	}

	paesKey, err := pearInitKey(pearKey16)
	if err != nil {
		return nil, nil, err
	}

	var plain32 [32]byte
	plain32[0] = 0x02
	plain32[4] = 0x01
	copy(plain32[requestBlobW16Offset:], innerKey16)

	var mappedPlain [32]byte
	for i := 0; i < 32; i++ {
		mappedPlain[i] = pt.blobPayloadMap[plain32[i]]
	}
	enc32, err := pearEncryptCBC(mappedPlain[:], iv16[:], paesKey)
	if err != nil {
		return nil, nil, err
	}
	var field32 [32]byte
	for i := 0; i < 32; i++ {
		field32[i] = pt.blobFieldMap[enc32[i]]
	}

	oaepPlain := make([]byte, 36)
	copy(oaepPlain[0:16], pearKey16)
	copy(oaepPlain[16:36], hmacKey20)
	oaepOut, err := rsa.EncryptOAEP(sha1.New(), oaepRng, pub, oaepPlain, nil)
	if err != nil || len(oaepOut) != rsa2048CipherBytes {
		return nil, nil, newError("nac_request_encrypt_failed", "RSA-OAEP encryption failed")
	}

	mac := hmac.New(sha1.New, hmacKey20)
	mac.Write(field32[:])
	tail := mac.Sum(nil)

	blob := make([]byte, RequestBlobBytes)
	copy(blob[0:10], requestBlobHeader[:])
	copy(blob[10:266], oaepOut)
	copy(blob[266:282], slot16)
	blob[282] = 0x00
	blob[283] = 0x00
	blob[284] = 0x00
	blob[285] = 0x20
	copy(blob[286:318], field32[:])
	copy(blob[318:338], tail)

	seedCopy := make([]byte, 16)
	copy(seedCopy, innerKey16)
	return blob, seedCopy, nil
}
