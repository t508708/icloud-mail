// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"testing"
)

func TestNacMergeDomergeStep2MatchesModel(t *testing.T) {
	got, err := domergeStep2(mustHex(t, vecMergeIn1), mustHex(t, vecMergeIn2))
	if err != nil {
		t.Fatalf("domergeStep2 error: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecMergeExp), got) {
		t.Fatalf("domergeStep2 mismatch")
	}
}

func TestNacMergeScrambleBodyMatchesModel(t *testing.T) {
	got, err := scrambleBody(mustHex(t, vecScrambleData), mustHex(t, vecScramblePad))
	if err != nil {
		t.Fatalf("scrambleBody error: %v", err)
	}
	if !bytes.Equal(mustHex(t, vecScrambleExp), got) {
		t.Fatalf("scrambleBody mismatch")
	}
}

func TestNacMergeScrambleBodyIsLenFieldPlusDataPlusPad(t *testing.T) {
	data := lcgStream(45, 100)
	pad := lcgStream(46, SessionScrambleTarget-100)
	out, err := scrambleBody(data, pad)
	if err != nil {
		t.Fatalf("scrambleBody error: %v", err)
	}
	if len(out) != 384 {
		t.Fatalf("expected 384 bytes, got %d", len(out))
	}
	raw := append(append([]byte{}, data...), pad...)
	if bytes.Equal(out, raw) {
		t.Fatalf("scrambled body must differ from raw data+pad")
	}
}

func TestNacMergeBoundaryAndErrors(t *testing.T) {
	// Zero-length pad when data == 380 bytes must succeed.
	fullData := lcgStream(77, SessionScrambleTarget)
	out, err := scrambleBody(fullData, nil)
	if err != nil {
		t.Fatalf("scrambleBody with 380-byte data and empty pad failed: %v", err)
	}
	if len(out) != 384 {
		t.Fatalf("expected 384 bytes, got %d", len(out))
	}

	if _, err := domergeStep2(make([]byte, 63), make([]byte, 64)); err == nil {
		t.Fatalf("expected error for 63-byte in1")
	}
	if _, err := domergeStep2(make([]byte, 64), make([]byte, 65)); err == nil {
		t.Fatalf("expected error for 65-byte in2")
	}
	if _, err := scrambleBody(make([]byte, 100), make([]byte, 100)); err == nil {
		t.Fatalf("expected error when len(data)+len(pad) != 380")
	}
}
