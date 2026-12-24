// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"sync"
	"testing"
)

func TestNacSignMatchesModel(t *testing.T) {
	for _, v := range vecNacSign {
		t.Run(v.label, func(t *testing.T) {
			sig, err := nacSign(mustHex(t, v.body576), mustHex(t, v.rand16), mustHex(t, v.blob480))
			if err != nil {
				t.Fatalf("nacSign failed: %v", err)
			}
			if !bytes.Equal(mustHex(t, v.sig16), sig) {
				t.Fatalf("vector %s mismatch:\n got=%x\nwant=%s", v.label, sig, v.sig16)
			}
		})
	}
}

func TestNacSignInputValidation(t *testing.T) {
	if _, err := nacSign(make([]byte, 575), make([]byte, 16), make([]byte, 480)); err == nil {
		t.Fatalf("expected error for 575-byte body")
	}
	if _, err := nacSign(make([]byte, 576), make([]byte, 15), make([]byte, 480)); err == nil {
		t.Fatalf("expected error for 15-byte rand16")
	}
	if _, err := nacSign(make([]byte, 576), make([]byte, 16), make([]byte, 479)); err == nil {
		t.Fatalf("expected error for 479-byte blob")
	}
}

func TestNacSignConcurrentSafety(t *testing.T) {
	v := vecNacSign[0]
	body := mustHex(t, v.body576)
	r16 := mustHex(t, v.rand16)
	blob := mustHex(t, v.blob480)
	want := mustHex(t, v.sig16)

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := nacSign(body, r16, blob)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(want, got) {
				errs <- newError("mismatch", "concurrent signature mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent nacSign error: %v", err)
	}
}
