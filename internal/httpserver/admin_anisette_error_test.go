package httpserver

import (
	"fmt"
	"testing"

	"icloud-api/internal/applenative"
)

func TestClassifyAdminUpstreamErrorCategoryAnisetteEnvMismatch(t *testing.T) {
	wrapped := fmt.Errorf("%w: %w: albert HTTP 401 ec=-29003", applenative.ErrAnisetteFailed, applenative.ErrAnisetteEnvMismatch)
	if got := classifyAdminUpstreamErrorCategory(wrapped); got != "anisette_env_mismatch" {
		t.Fatalf("wrapped env mismatch category = %q, want %q", got, "anisette_env_mismatch")
	}
	if got := classifyAdminUpstreamErrorCategory(applenative.ErrAnisetteEnvMismatch); got != "anisette_env_mismatch" {
		t.Fatalf("direct env mismatch category = %q, want %q", got, "anisette_env_mismatch")
	}
	if got := classifyAdminUpstreamErrorCategory(applenative.ErrAnisetteFailed); got != "anisette_unavailable" {
		t.Fatalf("generic anisette failure category = %q, want %q", got, "anisette_unavailable")
	}
}
