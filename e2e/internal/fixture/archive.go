package fixture

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// ArchiveCommand gives logical disk transfers a bounded five-minute lifetime.
func ArchiveCommand(t *testing.T, host VM, args ...string) (string, error) {
	t.Helper()

	return host.commandWithTimeout(t, 5*time.Minute, args...)
}

// ArchiveVolumeImage supplies the pinned host-platform Alpine image for Docker load.
func ArchiveVolumeImage(t *testing.T) []byte {
	t.Helper()

	image := upstreamImage(t, "SBXR_E2E_ALPINE")

	tag, err := name.NewTag("archive-test:latest")
	if err != nil {
		t.Fatal(err)
	}

	var archive bytes.Buffer
	if err := tarball.Write(tag, image, &archive); err != nil {
		t.Fatal(err)
	}

	return archive.Bytes()
}
