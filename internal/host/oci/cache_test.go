package oci

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestCachedVerificationCancellation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "blob")

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	const size = 1 << 30
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	timer := time.AfterFunc(10*time.Millisecond, cancel)
	defer timer.Stop()

	_, err = validCachedBlob(
		ctx,
		path,
		v1.Descriptor{Size: size, Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("0", 64)}},
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("local verification ignored cancellation: %v", err)
	}
}
