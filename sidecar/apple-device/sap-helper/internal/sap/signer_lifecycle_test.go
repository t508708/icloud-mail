package sap

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestSignerCloseConcurrentAndIdempotent(t *testing.T) {
	hardware := []byte{1, 2, 3, 4, 5, 6}
	s := &Signer{hardware: hardware}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if !s.closed {
		t.Fatal("signer was not closed")
	}
	for _, b := range hardware {
		if b != 0 {
			t.Fatal("hardware was not cleared")
		}
	}
	if _, err := s.Sign(context.Background(), []byte("x")); !errors.Is(err, errSignerClosed) {
		t.Fatalf("Sign after Close: %v", err)
	}
	if err := (*Signer)(nil).Close(); err != nil {
		t.Fatal(err)
	}
}
