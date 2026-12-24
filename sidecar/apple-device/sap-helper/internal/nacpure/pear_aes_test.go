// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestPearOracleEstablishKeyMatchesSo(t *testing.T) {
	pear16 := mustB64(t, vecOracleEstKeyArgB64)[:16]
	rk, err := pearEstablishKey(pear16)
	if err != nil {
		t.Fatalf("pearEstablishKey failed: %v", err)
	}
	ret := mustB64(t, vecOracleEstKeyRetB64)
	if !bytes.Equal(ret[:176], rk) {
		t.Fatalf("establishKey rounds mismatch")
	}
}

func TestPearOracleDecryptCBCReproducesBody576(t *testing.T) {
	pear16 := mustB64(t, vecOracleEstKeyArgB64)[:16]
	sess := mustB64(t, vecOracleSessInfoB64)
	rk, err := pearEstablishKey(pear16)
	if err != nil {
		t.Fatalf("pearEstablishKey failed: %v", err)
	}
	key16 := sess[1:17]
	bodyLen := binary.BigEndian.Uint32(sess[17:21])
	ptables := getPearTables()

	iv := make([]byte, 16)
	for i := 0; i < 16; i++ {
		iv[i] = ptables.skey[key16[i]]
	}
	ct := make([]byte, bodyLen)
	for i := uint32(0); i < bodyLen; i++ {
		ct[i] = ptables.skey[sess[21+i]]
	}
	pt, err := pearDecryptCBC(ct, iv, rk)
	if err != nil {
		t.Fatalf("pearDecryptCBC failed: %v", err)
	}
	pt2 := make([]byte, len(pt))
	for i := range pt {
		pt2[i] = ptables.sdat[pt[i]]
	}
	expect := mustB64(t, vecOracleBody576B64)
	if !bytes.Equal(expect, pt2[2:2+len(expect)]) {
		t.Fatalf("oracle body576 mismatch")
	}
}

func TestPearInitKeyMatchesModel(t *testing.T) {
	for _, v := range vecPearInitKey {
		got, err := pearInitKey(mustHex(t, v.key))
		if err != nil {
			t.Fatalf("seed=%d pearInitKey error: %v", v.seed, err)
		}
		if !bytes.Equal(mustHex(t, v.rk), got) {
			t.Fatalf("seed=%d pearInitKey mismatch", v.seed)
		}
	}
}

func TestPearEstablishKeyMatchesModel(t *testing.T) {
	for _, v := range vecPearEstablishKey {
		got, err := pearEstablishKey(mustHex(t, v.key))
		if err != nil {
			t.Fatalf("seed=%d pearEstablishKey error: %v", v.seed, err)
		}
		if !bytes.Equal(mustHex(t, v.rk), got) {
			t.Fatalf("seed=%d pearEstablishKey mismatch", v.seed)
		}
	}
}

func TestPearEncryptCBCMatchesModel(t *testing.T) {
	rk, err := pearInitKey(mustHex(t, vecPearEncKey))
	if err != nil {
		t.Fatalf("pearInitKey error: %v", err)
	}
	got, err := pearEncryptCBC(mustHex(t, vecPearEncPT), mustHex(t, vecPearEncIV), rk)
	if err != nil {
		t.Fatalf("pearEncryptCBC error: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecPearEncCT), got) {
		t.Fatalf("pearEncryptCBC mismatch")
	}
}

func TestPearDecryptCBCMatchesModel(t *testing.T) {
	got, err := pearDecryptCBC(mustHex(t, vecPearDec1CT), mustHex(t, vecPearDec1IV), mustHex(t, vecPearDec1RK))
	if err != nil {
		t.Fatalf("pearDecryptCBC error: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecPearDec1PT), got) {
		t.Fatalf("pearDecryptCBC vector 1 mismatch")
	}
}

func TestPearDecryptCBCMatchesModelVector2(t *testing.T) {
	got, err := pearDecryptCBC(mustHex(t, vecPearDec2CT), mustHex(t, vecPearDec2IV), mustHex(t, vecPearDec2RK))
	if err != nil {
		t.Fatalf("pearDecryptCBC error: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecPearDec2PT), got) {
		t.Fatalf("pearDecryptCBC vector 2 mismatch")
	}
}

func TestPearAesInputValidation(t *testing.T) {
	if _, err := pearInitKey(make([]byte, 15)); err == nil {
		t.Fatalf("expected error for 15-byte init key")
	}
	if _, err := pearEstablishKey(make([]byte, 17)); err == nil {
		t.Fatalf("expected error for 17-byte establish key")
	}
	rk := make([]byte, 176)
	iv := make([]byte, 16)
	if _, err := pearEncryptCBC(make([]byte, 15), iv, rk); err == nil {
		t.Fatalf("expected error for non-block-aligned plaintext")
	}
	if _, err := pearEncryptCBC(make([]byte, 16), make([]byte, 15), rk); err == nil {
		t.Fatalf("expected error for short iv")
	}
	if _, err := pearEncryptCBC(make([]byte, 16), iv, make([]byte, 175)); err == nil {
		t.Fatalf("expected error for short rk")
	}
	if _, err := pearDecryptCBC(make([]byte, 17), iv, rk); err == nil {
		t.Fatalf("expected error for non-block-aligned ciphertext")
	}
	if _, err := pearDecryptCBC(make([]byte, 16), make([]byte, 15), rk); err == nil {
		t.Fatalf("expected error for short iv")
	}
	if _, err := pearDecryptCBC(make([]byte, 16), iv, make([]byte, 175)); err == nil {
		t.Fatalf("expected error for short rk")
	}
}
