package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandRejectsInvalidArguments(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"wat"}, {"pack"}, {"push"}} {
		if err := run(t.Context(), args, &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestPackPrintsGuestIndexDigest(t *testing.T) {
	t.Parallel()

	images := t.TempDir()
	for _, arch := range []string{"amd64", "arm64"} {
		dir := filepath.Join(images, "linux-"+arch)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		var sums strings.Builder

		for _, name := range []string{"kernel", "root.ext4", "THIRD-PARTY.md"} {
			data := []byte(arch + name)
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}

			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
		}

		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dest := filepath.Join(t.TempDir(), "layout")

	var stdout bytes.Buffer
	if err := run(t.Context(), []string{
		"pack", "--version", "v1.2.3", "--images", images, "--out", dest,
	}, &stdout); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(dest, "index.json"))
	if err != nil {
		t.Fatal(err)
	}

	var index struct {
		Manifests []struct{ Digest string }
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}

	if len(index.Manifests) != 1 || stdout.String() != index.Manifests[0].Digest+"\n" {
		t.Fatalf("stdout is not guest index: %q", stdout.String())
	}

	if strings.TrimSpace(stdout.String()) == fmt.Sprintf("sha256:%x", sha256.Sum256(data)) {
		t.Fatal("stdout is the layout index digest")
	}
}
