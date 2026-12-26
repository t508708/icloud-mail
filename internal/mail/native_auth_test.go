package mail

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRedactNativeErrorPreservesUIDValidityMismatchWithoutLeakingSecrets(t *testing.T) {
	auth := NativeIMAPAuth{
		DSID:            "9876543210",
		MMEAuthToken:    "mme-top-secret-token",
		MailToken:       "mail-top-secret-token",
		ClientInfo:      "<MacBookPro18,1> <secret-client>",
		SessionIdentity: "session-secret-id",
		PrimaryEmail:    "owner@icloud.com",
	}

	rawErr := fmt.Errorf(
		"mark seen failed for %s %s %s: %w",
		auth.MMEAuthToken,
		auth.ClientInfo,
		auth.SessionIdentity,
		&UIDValidityMismatchError{Expected: 101, Actual: 202},
	)
	redacted := redactNativeError(rawErr, auth)
	if redacted == nil {
		t.Fatal("expected non-nil redacted error")
	}

	// Functional requirement: errors.As must recover *UIDValidityMismatchError.
	var mismatch *UIDValidityMismatchError
	if !errors.As(redacted, &mismatch) || mismatch == nil {
		t.Fatalf("expected errors.As(*UIDValidityMismatchError) to succeed, got %v", redacted)
	}
	if mismatch.Expected != 101 || mismatch.Actual != 202 {
		t.Fatalf("unexpected mismatch values: %+v", mismatch)
	}
	// Mutating returned copy must not mutate internal state.
	mismatch.Expected = 999
	var second *UIDValidityMismatchError
	if !errors.As(redacted, &second) || second.Expected != 101 || second.Actual != 202 {
		t.Fatalf("expected defensive copy on errors.As, got %+v", second)
	}

	// Security floor: Unwrap stays nil and no credentials leak in Error().
	if errors.Unwrap(redacted) != nil {
		t.Fatal("redacted native error must not expose raw wrapped error via errors.Unwrap")
	}
	msg := redacted.Error()
	for _, secret := range []string{
		auth.DSID,
		auth.MMEAuthToken,
		auth.MailToken,
		auth.ClientInfo,
		auth.SessionIdentity,
		auth.PrimaryEmail,
	} {
		if strings.Contains(msg, secret) {
			t.Fatalf("redacted error leaked secret %q in %q", secret, msg)
		}
	}
}
