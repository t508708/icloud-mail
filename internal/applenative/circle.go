package applenative

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

const circleGroup3072Hex = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD129024E088A67CC74020BBEA63B139B22514A08798E3404DDEF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7EDEE386BFB5A899FA5AE9F24117C4B1FE649286651ECE45B3DC2007CB8A163BF0598DA48361C55D39A69163FA8FD24CF5F83655D23DCA3AD961C62F356208552BB9ED529077096966D670C354E4ABC9804F1746C08CA18217C32905E462E36CE3BE39E772C180E86039B2783A2EC07A28FB5C55DF06F4C52C9DE2BCBF6955817183995497CEA956AE515D2261898FA051015728E5A8AAAC42DAD33170D04507A33A85521ABDF1CBA64ECFB850458DBEF0A8AEA71575D060C7DB3970F85A6E1E4C7ABF5AE8CDB0933D71E8C94E04A25619DCEE3D2261AD2EE6BF12FFA06D98A0864D87602733EC86A64521F2B18177B200CBBE117577A615D6C770988C0BAD946E208E24FA074E5AB3143DB5BFCE0FD108E4B82D120A93AD2CAFFFFFFFFFFFFFFFF"

type circleStep0 struct {
	Step    int
	Public  []byte
	Version int
	UUID    []byte
	Tag     []byte
}
type circleStep1 struct {
	Step int
	Body []byte
}
type circleStep1Body struct {
	Salt   []byte
	Public []byte
}
type circleStep2 struct {
	Step  int
	Proof []byte
}
type circleStep3 struct {
	Step    int
	Proof   []byte
	Payload []byte
}
type circleStep4 struct {
	Step    int
	Welcome []byte
	Extra   []byte `asn1:"optional"`
}
type circleStep5 struct {
	Step    int
	Voucher []byte
}
type circleSealed struct {
	Nonce      []byte
	Ciphertext []byte
	Tag        []byte
}

func circleHash(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

func circleN() *big.Int {
	n, _ := new(big.Int).SetString(circleGroup3072Hex, 16)
	return n
}

func circlePaddedG() []byte {
	p := make([]byte, 384)
	p[383] = 5
	return p
}

func circlePad384(v *big.Int) []byte {
	out := make([]byte, 384)
	if v == nil || v.Sign() <= 0 {
		return out
	}
	if v.BitLen() > 384*8 {
		v = new(big.Int).Mod(v, circleN())
	}
	return v.FillBytes(out)
}

func circleValidPublicKey(v, n *big.Int) bool {
	if v == nil || n == nil {
		return false
	}
	one := big.NewInt(1)
	nMinusOne := new(big.Int).Sub(n, one)
	return v.Cmp(one) > 0 && v.Cmp(nMinusOne) < 0
}

// PeekCirclePAKEStep reads only the routing integer, leaving body validation to
// the selected PAKE operation.
func PeekCirclePAKEStep(pakeB64 string) (int, bool) {
	if len(pakeB64) > 21848 {
		return 0, false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeB64))
	if err != nil || len(raw) > 16384 {
		return 0, false
	}
	var seq asn1.RawValue
	if decodeDER(raw, &seq) != nil || seq.Class != asn1.ClassUniversal || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		return 0, false
	}
	var step int
	if _, err := asn1.Unmarshal(seq.Bytes, &step); err != nil {
		return 0, false
	}
	return step, true
}

func circleXOR(nBytes, paddedG []byte) []byte {
	xor := circleHash(nBytes)
	hg := circleHash(paddedG)
	for i := range xor {
		xor[i] ^= hg[i]
	}
	return xor
}

func circleAESKey(srpKey []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, srpKey, nil, "recv->send", 16)
}

func decodeDER(raw []byte, out any) error {
	rest, err := asn1.Unmarshal(raw, out)
	if err != nil || len(rest) != 0 {
		return ErrCircleProtocol
	}
	return nil
}

func circleRandom6Digits() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// CircleClient implements the requester (steps 0, 2, 4) of Apple IDMS Circle pairing.
type CircleClient struct {
	dsid        string
	transaction string
	secretA     *big.Int
	publicA     *big.Int
	salt        []byte
	publicB     *big.Int
	key         []byte
	m2          []byte
}

func NewCircleClient(dsid string) (*CircleClient, string, error) {
	if _, err := strconv.ParseUint(dsid, 10, 64); err != nil {
		return nil, "", ErrCircleProtocol
	}
	secret := make([]byte, 32)
	idUUID := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		return nil, "", err
	}
	if _, err := rand.Read(idUUID); err != nil {
		return nil, "", err
	}
	txRand, err := rand.Int(rand.Reader, big.NewInt(1<<31-1))
	if err != nil {
		return nil, "", err
	}
	a := new(big.Int).SetBytes(secret)
	if a.Sign() == 0 {
		a = big.NewInt(1)
	}
	n := circleN()
	pubA := new(big.Int).Exp(big.NewInt(5), a, n)
	der, err := asn1.Marshal(circleStep0{
		Step:    0,
		Public:  circlePad384(pubA),
		Version: 1,
		UUID:    idUUID,
		Tag:     []byte("o"),
	})
	if err != nil {
		return nil, "", err
	}
	client := &CircleClient{
		dsid:        dsid,
		transaction: fmt.Sprintf("%d-0", txRand.Int64()+1),
		secretA:     a,
		publicA:     pubA,
	}
	return client, base64.StdEncoding.EncodeToString(der), nil
}

func (c *CircleClient) Transaction() string { return c.transaction }

func (c *CircleClient) AcceptStep1(pakeB64 string) error {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeB64))
	if err != nil || len(raw) > 16384 {
		return ErrCircleProtocol
	}
	var s1 circleStep1
	if err := decodeDER(raw, &s1); err != nil || s1.Step != 1 {
		return ErrCircleProtocol
	}
	var body circleStep1Body
	if err := decodeDER(s1.Body, &body); err != nil || len(body.Salt) == 0 || len(body.Public) == 0 || len(body.Public) > 384 {
		return ErrCircleProtocol
	}
	n := circleN()
	b := new(big.Int).SetBytes(body.Public)
	if !circleValidPublicKey(b, n) {
		return ErrCircleProtocol
	}
	c.salt = append([]byte(nil), body.Salt...)
	c.publicB = b
	return nil
}

func (c *CircleClient) Prove(pairingCode string) (string, error) {
	if len(pairingCode) != 6 || strings.Trim(pairingCode, "0123456789") != "" || c.publicB == nil {
		return "", ErrCircleProtocol
	}
	n := circleN()
	if !circleValidPublicKey(c.publicA, n) || !circleValidPublicKey(c.publicB, n) {
		return "", ErrCircleProtocol
	}
	g := big.NewInt(5)
	nBytes := circlePad384(n)
	paddedG := circlePaddedG()
	aBytes := circlePad384(c.publicA)
	bBytes := circlePad384(c.publicB)
	k := new(big.Int).SetBytes(circleHash(nBytes, paddedG))
	u := new(big.Int).SetBytes(circleHash(aBytes, bBytes))
	if u.Sign() == 0 {
		return "", ErrCircleProtocol
	}
	x := new(big.Int).SetBytes(circleHash(c.salt, circleHash([]byte(c.dsid+":"+pairingCode))))
	gx := new(big.Int).Exp(g, x, n)
	kgx := new(big.Int).Mod(new(big.Int).Mul(k, gx), n)
	base := new(big.Int).Mod(new(big.Int).Sub(c.publicB, kgx), n)
	exp := new(big.Int).Add(c.secretA, new(big.Int).Mul(u, x))
	premaster := new(big.Int).Exp(base, exp, n)
	premasterBytes := circlePad384(premaster)
	defer clear(premasterBytes)
	key := circleHash(premasterBytes)
	m1 := circleHash(circleXOR(nBytes, paddedG), circleHash([]byte(c.dsid)), c.salt, aBytes, bBytes, key)
	m2 := circleHash(aBytes, m1, key)
	c.key = key
	c.m2 = m2

	der, err := asn1.Marshal(circleStep2{Step: 2, Proof: m1})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

func (c *CircleClient) ReceiveStep3(pakeB64 string) (string, error) {
	if len(c.key) == 0 || len(c.m2) == 0 {
		return "", ErrCircleProtocol
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeB64))
	if err != nil || len(raw) > 16384 {
		return "", ErrCircleProtocol
	}
	var s3 circleStep3
	if err := decodeDER(raw, &s3); err != nil || s3.Step != 3 {
		return "", ErrCircleProtocol
	}
	if !hmac.Equal(s3.Proof, c.m2) {
		return "", ErrCircleProtocol
	}
	var box circleSealed
	if err := decodeDER(s3.Payload, &box); err != nil || len(box.Nonce) != 16 || len(box.Tag) != 16 {
		return "", ErrCircleProtocol
	}
	aesKey, err := circleAESKey(c.key)
	if err != nil {
		return "", err
	}
	defer clear(aesKey)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		return "", err
	}
	combined := append(append([]byte(nil), box.Ciphertext...), box.Tag...)
	plain, err := gcm.Open(nil, box.Nonce, combined, nil)
	if err != nil {
		return "", ErrCircleProtocol
	}
	defer clear(plain)
	var rv asn1.RawValue
	if err := decodeDER(plain, &rv); err != nil || rv.Class != asn1.ClassUniversal || rv.Tag != asn1.TagUTF8String {
		return "", ErrCircleProtocol
	}
	code := string(rv.Bytes)
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		return "", ErrCircleProtocol
	}
	return code, nil
}

func (c *CircleClient) BuildStep4(welcome []byte) (string, error) {
	if len(c.key) == 0 || len(c.m2) == 0 {
		return "", ErrCircleProtocol
	}
	s4DER, err := asn1.Marshal(circleStep4{Step: 4, Welcome: welcome})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s4DER), nil
}

// CircleResponder implements the trusted-device responder (steps 1, 3, 5).
type CircleResponder struct {
	dsid        string
	transaction string
	idmsData    string
	pairingCode string
	salt        []byte
	publicA     *big.Int
	publicB     *big.Int
	key         []byte
	m1          []byte
	m2          []byte
}

func NewCircleResponder(dsid, transaction, idmsData, pakeStep0B64 string) (*CircleResponder, string, error) {
	if _, err := strconv.ParseUint(dsid, 10, 64); err != nil || transaction == "" || idmsData == "" {
		return nil, "", ErrCircleProtocol
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeStep0B64))
	if err != nil || len(raw) > 16384 {
		return nil, "", ErrCircleProtocol
	}
	var s0 circleStep0
	if err := decodeDER(raw, &s0); err != nil || s0.Step != 0 || s0.Version != 1 || len(s0.UUID) != 16 || string(s0.Tag) != "o" {
		return nil, "", ErrCircleProtocol
	}
	n := circleN()
	a := new(big.Int).SetBytes(s0.Public)
	if len(s0.Public) > 384 || !circleValidPublicKey(a, n) {
		return nil, "", ErrCircleProtocol
	}
	otp, err := circleRandom6Digits()
	if err != nil {
		return nil, "", err
	}
	salt := make([]byte, 16)
	secretB := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, "", err
	}
	if _, err := rand.Read(secretB); err != nil {
		return nil, "", err
	}
	b := new(big.Int).SetBytes(secretB)
	if b.Sign() == 0 {
		b = big.NewInt(1)
	}
	g := big.NewInt(5)
	nBytes := circlePad384(n)
	paddedG := circlePaddedG()
	k := new(big.Int).SetBytes(circleHash(nBytes, paddedG))
	x := new(big.Int).SetBytes(circleHash(salt, circleHash([]byte(dsid+":"+otp))))
	v := new(big.Int).Exp(g, x, n)
	pubB := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(k, v), new(big.Int).Exp(g, b, n)), n)
	if !circleValidPublicKey(pubB, n) {
		return nil, "", ErrCircleProtocol
	}
	aBytes := circlePad384(a)
	bBytes := circlePad384(pubB)
	u := new(big.Int).SetBytes(circleHash(aBytes, bBytes))
	if u.Sign() == 0 {
		return nil, "", ErrCircleProtocol
	}
	premaster := new(big.Int).Exp(new(big.Int).Mod(new(big.Int).Mul(a, new(big.Int).Exp(v, u, n)), n), b, n)
	premasterBytes := circlePad384(premaster)
	defer clear(premasterBytes)
	key := circleHash(premasterBytes)
	m1 := circleHash(circleXOR(nBytes, paddedG), circleHash([]byte(dsid)), salt, aBytes, bBytes, key)
	m2 := circleHash(aBytes, m1, key)

	bodyDER, err := asn1.Marshal(circleStep1Body{Salt: salt, Public: circlePad384(pubB)})
	if err != nil {
		return nil, "", err
	}
	s1DER, err := asn1.Marshal(circleStep1{Step: 1, Body: bodyDER})
	if err != nil {
		return nil, "", err
	}
	resp := &CircleResponder{
		dsid:        dsid,
		transaction: transaction,
		idmsData:    idmsData,
		pairingCode: otp,
		salt:        salt,
		publicA:     a,
		publicB:     pubB,
		key:         key,
		m1:          m1,
		m2:          m2,
	}
	return resp, base64.StdEncoding.EncodeToString(s1DER), nil
}

func (r *CircleResponder) PairingCode() string { return r.pairingCode }

func (r *CircleResponder) RespondStep2(pakeStep2B64, sixDigitCode string) (string, error) {
	if err := r.VerifyStep2Proof(pakeStep2B64); err != nil {
		return "", err
	}
	return r.SealStep3(sixDigitCode)
}

func (r *CircleResponder) VerifyStep2Proof(pakeStep2B64 string) error {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeStep2B64))
	if err != nil || len(raw) > 16384 {
		return ErrCircleProtocol
	}
	var s2 circleStep2
	if err := decodeDER(raw, &s2); err != nil || s2.Step != 2 {
		return ErrCircleProtocol
	}
	if !hmac.Equal(s2.Proof, r.m1) {
		return errors.New("circle pairing proof mismatch")
	}
	return nil
}

// SealStep3 must be called only after VerifyStep2Proof succeeds.
func (r *CircleResponder) SealStep3(sixDigitCode string) (string, error) {
	if len(sixDigitCode) != 6 || strings.Trim(sixDigitCode, "0123456789") != "" {
		return "", ErrCircleProtocol
	}
	aesKey, err := circleAESKey(r.key)
	if err != nil {
		return "", err
	}
	defer clear(aesKey)
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, 16)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	plainDER, err := asn1.Marshal(asn1.RawValue{
		Class: asn1.ClassUniversal,
		Tag:   asn1.TagUTF8String,
		Bytes: []byte(sixDigitCode),
	})
	if err != nil {
		return "", err
	}
	defer clear(plainDER)
	sealedRaw := gcm.Seal(nil, nonce, plainDER, nil)
	ctLen := len(sealedRaw) - 16
	boxDER, err := asn1.Marshal(circleSealed{
		Nonce:      nonce,
		Ciphertext: sealedRaw[:ctLen],
		Tag:        sealedRaw[ctLen:],
	})
	if err != nil {
		return "", err
	}
	s3DER, err := asn1.Marshal(circleStep3{Step: 3, Proof: r.m2, Payload: boxDER})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s3DER), nil
}

func (r *CircleResponder) RespondStep4(pakeStep4B64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pakeStep4B64))
	if err != nil || len(raw) > 16384 {
		return "", ErrCircleProtocol
	}
	var s4 circleStep4
	if err := decodeDER(raw, &s4); err != nil || s4.Step != 4 {
		return "", ErrCircleProtocol
	}
	s5DER, err := asn1.Marshal(circleStep5{Step: 5, Voucher: []byte{}})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s5DER), nil
}
