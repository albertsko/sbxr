package main

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/guestdist"
	localcli "github.com/albertsko/sbxr/internal/local/cli"
)

const guestTestVersion = "v1.2.3"

func TestGuestReleaseIdentity(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		version string
		digest  string
		valid   bool
	}{
		{version: "", digest: "", valid: true},
		{version: guestTestVersion, digest: "sha256:" + strings.Repeat("a", 64), valid: true},
		{version: guestTestVersion, digest: "", valid: false},
		{version: "", digest: "sha256:" + strings.Repeat("a", 64), valid: false},
		{version: "v1", digest: "sha256:" + strings.Repeat("a", 64), valid: false},
		{version: guestTestVersion, digest: "sha256:bad", valid: false},
	} {
		_, err := releaseGuest(tt.version, tt.digest)
		if (err == nil) != tt.valid {
			t.Errorf("releaseGuest(%q, %q) = %v", tt.version, tt.digest, err)
		}
	}
}

func TestDoctorGuestOffline(t *testing.T) {
	t.Parallel()
	store := guestdist.NewStore(t.TempDir(), t.TempDir())
	builtin := guestdist.Ref{Version: guestTestVersion, Compatibility: 1, Digest: "sha256:" + strings.Repeat("a", 64)}

	check := doctorGuest(t.Context(), store, builtin)
	if check.Status != localcli.CheckFail || !strings.Contains(check.Detail, builtin.Digest) ||
		!strings.Contains(check.Detail, builtin.Version) || !strings.Contains(check.Detail, "missing") {
		t.Fatalf("missing offline guest = %+v", check)
	}
}
