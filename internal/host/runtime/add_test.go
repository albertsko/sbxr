package runtime

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/disk"
)

const (
	addName     = "dev"
	archiveFlag = "--archive"
)

func addStore(t *testing.T) config.Store {
	t.Helper()

	return config.Store{Config: t.TempDir(), State: t.TempDir(), Cache: t.TempDir()}
}

func testArchive(t *testing.T, layer string) ([]byte, string) {
	t.Helper()

	var data bytes.Buffer

	w := tar.NewWriter(&data)
	write := func(name, content string) {
		t.Helper()

		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	blob := func(kind, content string) string {
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
		write("blobs/sha256/"+sum, content)

		return fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.%s","digest":"sha256:%s","size":%d}`, kind, sum, len(content))
	}

	write("oci-layout", `{"imageLayoutVersion":"1.0.0"}`)

	layerDesc := blob("layer.v1.tar", layer)
	cfg := blob("config.v1+json", fmt.Sprintf(`{"architecture":%q,"os":"linux",
		"config":{"Entrypoint":["/init"],"Cmd":["run"],"Env":["A=B"],"User":"123","WorkingDir":"/app","StopSignal":"SIGINT"},
		"rootfs":{"type":"layers","diff_ids":["sha256:%x"]}}`, runtime.GOARCH, sha256.Sum256([]byte(layer))))
	manifest := fmt.Sprintf(`{"schemaVersion":2,"config":%s,"layers":[%s]}`, cfg, layerDesc)
	write("index.json", `{"schemaVersion":2,"manifests":[`+blob("manifest.v1+json", manifest)+`]}`)

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return data.Bytes(), fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))
}

func TestAddArchive(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"mke2fs", "debugfs"} {
		if _, err := disk.LookupTool(name); err != nil {
			t.Skip(err)
		}
	}

	store := addStore(t)
	data, digest := testArchive(t, strings.Repeat("\x00", 1024))
	args := []string{archiveFlag, "-", addName, "--disk", "32m", "--mem", "1024M", "--cpu", "3"}

	var out bytes.Buffer

	if err := add(t.Context(), store, args, bytes.NewReader(data), &out); err != nil {
		t.Fatal(err)
	}

	meta, settings, err := store.Load(addName)
	if err != nil {
		t.Fatal(err)
	}

	if meta.Digest != digest || meta.Source != "archive:-" || meta.Arch != runtime.GOARCH ||
		!strings.Contains(out.String(), digest) || !strings.Contains(out.String(), meta.Source) {
		t.Fatalf("image identity: %+v, output: %s", meta, &out)
	}

	if !slices.Equal(meta.Entrypoint, []string{"/init"}) || !slices.Equal(meta.Cmd, []string{"run"}) ||
		!slices.Equal(meta.Env, []string{"A=B"}) || meta.User != "123" || meta.WorkingDir != "/app" || meta.StopSignal != "SIGINT" {
		t.Fatalf("process: %+v", meta)
	}

	if meta.Disk != "32MiB" || settings.CPU != 3 || settings.Mem != "1GiB" || settings.Docker {
		t.Fatalf("disk %s, settings %+v", meta.Disk, settings)
	}

	info, err := os.Stat(filepath.Join(store.Dir(addName), "disk.raw"))
	if err != nil || info.Size() != 32<<20 {
		t.Fatalf("disk: %v, %v", info, err)
	}
}

func TestAddRejectsInvalidInputBeforeReading(t *testing.T) {
	t.Parallel()

	store := addStore(t)

	for _, args := range [][]string{
		{},
		{addName, "extra"},
		{"../dev"},
		{addName, archiveFlag, "-"},
		{addName, "--image", "example"},
		{addName, "--cpu", "0"},
		{addName, "--mem", "2"},
		{addName, "--disk", "0G"},
	} {
		in := strings.NewReader("unread")

		err := add(t.Context(), store, append(args, archiveFlag, "-"), in, io.Discard)
		if err == nil || in.Len() != len("unread") {
			t.Fatalf("args %q: %v, remaining bytes %d", args, err, in.Len())
		}
	}
}

func TestAddFailedLayerLeavesNoVM(t *testing.T) {
	t.Parallel()

	store := addStore(t)
	data, _ := testArchive(t, "not a tar")

	path := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	err := add(t.Context(), store, []string{addName, archiveFlag, path}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "layer 0") {
		t.Fatalf("expected layer failure, got %v", err)
	}

	if _, err := os.Stat(store.Path(addName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no config: %v", err)
	}

	entries, err := os.ReadDir(store.Dir(""))
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging directory: %v, %v", entries, err)
	}
}
