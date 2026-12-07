package vmstore

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

func importConfig() vm.Config {
	c := vm.DefaultConfig(
		vm.Image{Ref: "registry.test/import:latest", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
	c.DiskGiB = 1
	c.Autostart = true
	c.Image.Config = vm.ImageConfig{
		Entrypoint: []string{"/entry"},
		Cmd:        []string{"serve"},
		Env:        []string{"A=B"},
		WorkingDir: "/work",
		User:       "1000",
		StopSignal: "SIGTERM",
	}
	c.CPUs = 3
	c.MemoryMiB = 3072
	c.Egress.Mode = "all"
	c.DNS.Mode = "host"
	c.DNS.PrivateDomains = []string{"private.example"}
	c.Credentials = []vm.Credential{
		{Host: "git.example", Secret: "git-token"},
		{Host: "api.example", Secret: "api-token"},
	}
	c.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: 8080, GuestPort: 80, Proto: "tcp"}}

	return c
}

func importStore(t *testing.T) Store {
	t.Helper()
	return Store{State: filepath.Join(t.TempDir(), "state"), Run: testRunDir}
}

func importFixture(t *testing.T, order []string, change func(*archiveManifest)) (string, vm.Config) {
	t.Helper()

	c := importConfig()

	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}

	data = append([]byte(" \n"), data...)
	dir := t.TempDir()

	disk, err := os.Create(filepath.Join(dir, "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	if err := disk.Truncate(1 << 30); err != nil {
		t.Fatal(err)
	}

	for _, offset := range []int64{4096, (1 << 20) - 3, (1 << 30) - 8192} {
		if _, err := disk.WriteAt([]byte("payload"), offset); err != nil {
			t.Fatal(err)
		}
	}

	hash := sha256.New()
	if _, err := io.Copy(hash, disk); err != nil {
		t.Fatal(err)
	}

	manifest := archiveManifest{
		Version: 1, BootABI: 1, Arch: runtime.GOARCH,
		Config: archiveFile{Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
		Disk:   archiveFile{Size: 1 << 30, SHA256: fmt.Sprintf("sha256:%x", hash.Sum(nil))},
	}
	if change != nil {
		change(&manifest)
	}

	metadata, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}

	filename := filepath.Join(dir, "archive.zst")

	file, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	encoder, err := zstd.NewWriter(file, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}

	writer := tar.NewWriter(encoder)

	for _, name := range order {
		if name == archiveDiskName {
			if _, err := disk.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}

			if err := writer.WriteHeader(
				&tar.Header{Name: name, Mode: 0o600, Size: 1 << 30, Typeflag: tar.TypeReg, Format: tar.FormatGNU},
			); err != nil {
				t.Fatal(err)
			}

			if _, err := io.Copy(writer, disk); err != nil {
				t.Fatal(err)
			}

			continue
		}

		payload := data
		if name == archiveManifestName {
			payload = metadata
		}

		if err := writer.WriteHeader(
			&tar.Header{Name: name, Mode: 0o600, Size: int64(len(payload)), Typeflag: tar.TypeReg},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := writer.Write(payload); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}

	if err := file.Chmod(0o644); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}

	return filename, c
}

func TestImportVerifiedVM(t *testing.T) {
	t.Parallel()

	orders := [][]string{
		{archiveManifestName, archiveConfigName, archiveDiskName},
		{archiveManifestName, archiveDiskName, archiveConfigName},
		{archiveConfigName, archiveManifestName, archiveDiskName},
		{archiveConfigName, archiveDiskName, archiveManifestName},
		{archiveDiskName, archiveManifestName, archiveConfigName},
		{archiveDiskName, archiveConfigName, archiveManifestName},
	}
	for i, order := range orders {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			filename, _ := importFixture(t, order, nil)
			s := importStore(t)

			result, err := s.Import(t.Context(), filename, "restored")
			if err != nil || !result.Published {
				t.Fatalf("import: %+v %v", result, err)
			}

			disk := filepath.Join(s.State, "vms", "restored", archiveDiskName)

			file, err := os.Open(disk)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()

			directory, err := os.Stat(filepath.Dir(disk))
			if err != nil || directory.Mode().Perm() != 0o700 {
				t.Fatalf("VM directory mode: %v %v", directory, err)
			}

			info, err := file.Stat()
			if err != nil || info.Size() != 1<<30 {
				t.Fatalf("size: %v %v", info, err)
			}

			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok || stat.Blocks*512 >= (1<<30)/8 {
				t.Fatalf("not sparse: %+v", stat)
			}

			source, err := os.Open(filepath.Join(filepath.Dir(filename), "source"))
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()

			want, got := sha256.New(), sha256.New()
			if _, err := io.Copy(want, source); err != nil {
				t.Fatal(err)
			}

			if _, err := io.Copy(got, file); err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(want.Sum(nil), got.Sum(nil)) {
				t.Fatal("restored hash differs")
			}

			for _, name := range []string{archiveDiskName, archiveConfigName} {
				info, err := os.Stat(filepath.Join(s.State, "vms", "restored", name))
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("payload mode: %v %v", info, err)
				}
			}
		})
	}
}

func TestImportSanitizesConfig(t *testing.T) {
	t.Parallel()
	filename, original := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	s := importStore(t)

	result, err := s.Import(t.Context(), filename, "safe")
	if err != nil || !result.Published {
		t.Fatalf("import: %+v %v", result, err)
	}

	if !reflect.DeepEqual(result.DroppedHosts, []string{"api.example", "git.example"}) {
		t.Fatalf("dropped: %v", result.DroppedHosts)
	}

	got, err := s.Read("safe")
	if err != nil {
		t.Fatal(err)
	}

	original.Autostart = false

	original.Credentials = []vm.Credential{}
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("sanitized config = %+v, want %+v", got, original)
	}

	if _, err := os.Stat(filepath.Join(s.Run, "vms", "safe")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("runtime created: %v", err)
	}
}

func TestImportArchiveStream(t *testing.T) {
	const (
		duplicateMember = "duplicate member"
		multipleFrames  = "multiple frames"
		extensionKind   = "extension"
		oversizedKind   = "oversized"
		extraFrame      = "extra frame"
	)

	t.Parallel()

	var raw bytes.Buffer

	writer := tar.NewWriter(&raw)
	for _, member := range []struct{ name, data string }{
		{archiveConfigName, "{}"}, {archiveDiskName, "x"}, {archiveManifestName, "{}"},
	} {
		if err := writer.WriteHeader(
			&tar.Header{Name: member.name, Size: int64(len(member.data)), Mode: 0o600, Typeflag: tar.TypeReg},
		); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(writer, member.data); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	base := raw.Bytes()

	for _, kind := range []string{
		duplicateMember, "traversal", extensionKind, oversizedKind, "padding",
		"single end", "bad end", "missing member", "decoded trailer",
		"concatenated tar", "truncated frame", "checksum", extraFrame,
		"truncated next frame", "valid stream", multipleFrames,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			data := bytes.Clone(base)

			switch kind {
			case duplicateMember:
				data = append(bytes.Clone(data[:3072]), data[:512]...)
			case "traversal", extensionKind, oversizedKind:
				var header bytes.Buffer

				w := tar.NewWriter(&header)

				h := tar.Header{Name: "../chosen", Size: 1, Typeflag: tar.TypeReg}

				if kind == oversizedKind {
					h.Name = archiveConfigName
					h.Size = archiveConfigLimit + 1
				}
				// Physical extension headers are produced directly, since archive/tar reserves them.
				if kind == extensionKind {
					data[156] = tar.TypeXHeader
					for i := 148; i < 156; i++ {
						data[i] = ' '
					}

					sum := 0
					for _, b := range data[:512] {
						sum += int(b)
					}

					copy(data[148:156], fmt.Appendf(nil, "%06o\x00 ", sum))

					break
				}

				if err := w.WriteHeader(&h); err != nil {
					t.Fatal(err)
				}

				data = append(bytes.Clone(header.Bytes()), data[512:]...)
			case "padding":
				data[514] = 1
			case "single end":
				data = data[:len(data)-512]
			case "bad end":
				data[len(data)-1] = 1
			case "missing member":
				data = append(bytes.Clone(data[:2048]), make([]byte, 1024)...)
			case "decoded trailer":
				data = append(data, 1)
			case "concatenated tar":
				data = append(data, base...)
			}

			var compressed bytes.Buffer

			encoder, err := zstd.NewWriter(&compressed, zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(true))
			if err != nil {
				t.Fatal(err)
			}

			first := data
			if kind == multipleFrames {
				first = data[:len(data)-512]
			}

			if _, err := encoder.Write(first); err != nil {
				t.Fatal(err)
			}

			if err := encoder.Close(); err != nil {
				t.Fatal(err)
			}

			encoded := bytes.Clone(compressed.Bytes())

			if kind == multipleFrames {
				extra, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}

				encoded = append(encoded, extra.EncodeAll(data[len(data)-512:], nil)...)
				extra.Close()
			}

			switch kind {
			case "truncated frame":
				encoded = encoded[:len(encoded)-1]
			case "checksum":
				encoded[len(encoded)-1] ^= 1
			case extraFrame:
				extra, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
				if err != nil {
					t.Fatal(err)
				}

				encoded = append(encoded, extra.EncodeAll([]byte{1}, nil)...)
				extra.Close()
			case "truncated next frame":
				encoded = append(encoded, 0x28, 0xb5, 0x2f, 0xfd)
			}

			disk, err := os.Create(filepath.Join(t.TempDir(), "disk"))
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()

			contents, err := readImportArchive(t.Context(), bytes.NewReader(encoded), disk)
			if kind == "valid stream" || kind == multipleFrames {
				if err != nil || contents.diskSize != 1 || string(contents.configData) != "{}" ||
					string(contents.manifestData) != "{}" ||
					contents.diskDigest != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("x"))) {
					t.Fatalf("valid stream: %+v %v", contents, err)
				}

				return
			}

			if err == nil {
				t.Fatal("unsafe archive accepted")
			}

			if kind == duplicateMember && !strings.Contains(err.Error(), "duplicate archive member") {
				t.Fatalf("duplicate payload consumed: %v", err)
			}
		})
	}
}

func TestImportRejectsManifestMismatch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*archiveManifest)
	}{
		{"config size", func(m *archiveManifest) { m.Config.Size++ }},
		{"disk size", func(m *archiveManifest) { m.Disk.Size++ }},
		{"config digest", func(m *archiveManifest) { m.Config.SHA256 = "sha256:" + strings.Repeat("0", 64) }},
		{"disk digest", func(m *archiveManifest) { m.Disk.SHA256 = "sha256:" + strings.Repeat("0", 64) }},
		{"version", func(m *archiveManifest) { m.Version = 2 }},
		{"boot abi", func(m *archiveManifest) { m.BootABI = 2 }},
		{"architecture", func(m *archiveManifest) {
			m.Arch = archiveTestAMD64
			if runtime.GOARCH == archiveTestAMD64 {
				m.Arch = "arm64"
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			filename, _ := importFixture(
				t,
				[]string{archiveManifestName, archiveDiskName, archiveConfigName},
				tc.change,
			)
			s := importStore(t)

			result, err := s.Import(t.Context(), filename, "invalid")
			if err == nil || result.Published || len(result.DroppedHosts) != 0 {
				t.Fatalf("unverified import: %+v %v", result, err)
			}

			assertImportAbsent(t, s, "invalid")
		})
	}
}

func assertImportAbsent(t *testing.T, s Store, name string) {
	t.Helper()

	if _, err := os.Lstat(filepath.Join(s.State, "vms", name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VM published: %v", err)
	}

	stages, err := filepath.Glob(filepath.Join(s.State, "vms", "."+name+".stage-*"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("stages remain: %v %v", stages, err)
	}
}

func TestImportSourceAndTarget(t *testing.T) {
	const (
		fifoSource      = "fifo source"
		directorySource = "directory source"
		targetFile      = "target file"
		targetSymlink   = "target symlink"
		targetDirectory = "target directory"
		busyKind        = "busy"
		canceledKind    = "canceled"
	)

	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, kind := range []string{
		"symlink source", fifoSource, directorySource, targetFile, targetSymlink, targetDirectory,
		busyKind, "invalid name", "long socket", canceledKind,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s := importStore(t)
			source := filename
			name := "target"

			switch kind {
			case "symlink source":
				source = filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(filename, source); err != nil {
					t.Fatal(err)
				}
			case fifoSource:
				source = filepath.Join(t.TempDir(), "fifo")
				if err := syscall.Mkfifo(source, 0o600); err != nil {
					t.Fatal(err)
				}
			case directorySource:
				source = t.TempDir()
			case targetFile, targetSymlink, targetDirectory:
				root := filepath.Join(s.State, "vms")
				if err := os.MkdirAll(root, 0o700); err != nil {
					t.Fatal(err)
				}

				target := filepath.Join(root, name)

				switch kind {
				case targetFile:
					if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
						t.Fatal(err)
					}
				case targetSymlink:
					if err := os.Symlink("missing member", target); err != nil {
						t.Fatal(err)
					}
				case targetDirectory:
					if err := os.Mkdir(target, 0o700); err != nil {
						t.Fatal(err)
					}
				}

				before, err := os.Lstat(target)
				if err != nil {
					t.Fatal(err)
				}

				result, err := s.Import(t.Context(), source, name)
				if !errors.Is(err, os.ErrExist) || result.Published {
					t.Fatalf("collision: %+v %v", result, err)
				}

				after, err := os.Lstat(target)
				if err != nil || !os.SameFile(before, after) {
					t.Fatalf("target replaced: %v", err)
				}

				return
			case busyKind:
				lock, err := s.Lock(name)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			case "invalid name":
				name = "../escape"
			case "long socket":
				s.Run = "/" + strings.Repeat("a", 120)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if kind == canceledKind {
				cancel()
			}

			result, err := s.Import(ctx, source, name)
			if err == nil || result.Published || len(result.DroppedHosts) != 0 {
				t.Fatalf("unsafe import: %+v %v", result, err)
			}

			if (kind == fifoSource || kind == directorySource) && !strings.Contains(err.Error(), "regular file") {
				t.Fatalf("nonregular input reached decoder: %v", err)
			}

			if kind == busyKind && !errors.Is(err, ErrBusy) {
				t.Fatalf("lock contention: %v", err)
			}

			if kind == canceledKind && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}

			if name == "target" {
				assertImportAbsent(t, s, name)
			}
		})
	}
}

func TestImportPublication(t *testing.T) {
	const (
		collisionKind  = "collision"
		cancelKind     = "cancel"
		durabilityKind = "durability"
	)

	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, kind := range []string{collisionKind, cancelKind, durabilityKind, "stage failure", "cleanup"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s := importStore(t)

			root := filepath.Join(s.State, "vms")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}

			abandoned := filepath.Join(root, ".target.stage-abandoned")

			unrelated := filepath.Join(root, ".other.stage-abandoned")
			for _, path := range []string{abandoned, unrelated} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			observed := false
			s.afterSync = func(path string) {
				if filepath.Dir(path) != root || !strings.HasPrefix(filepath.Base(path), ".target.stage-") {
					return
				}

				observed = true
				lock, err := s.Lock("target")
				if lock != nil {
					lock.Close()
				}

				if !errors.Is(err, ErrBusy) {
					t.Fatalf("lock released before publication: %v", err)
				}

				data, err := os.ReadFile(filepath.Join(path, archiveConfigName))
				if err != nil {
					t.Fatal(err)
				}

				var config vm.Config
				if err := json.Unmarshal(data, &config); err != nil {
					t.Fatal(err)
				}

				if config.Autostart || len(config.Credentials) != 0 {
					t.Fatal("unsafe staged config")
				}

				switch kind {
				case collisionKind:
					if err := os.Mkdir(filepath.Join(root, "target"), 0o700); err != nil {
						t.Fatal(err)
					}
				case cancelKind:
					cancel()
				case durabilityKind:
					t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

					if err := os.Chmod(root, 0o300); err != nil {
						t.Fatal(err)
					}
				case "stage failure":
					// Move the real stage away so final publication fails without a production fault hook.
					moved := filepath.Join(root, ".moved")
					if err := os.Rename(path, moved); err != nil {
						t.Fatal(err)
					}

					t.Cleanup(func() { _ = os.RemoveAll(moved) })
				}
			}
			result, err := s.Import(ctx, filename, "target")

			if !observed {
				t.Fatal("stage sync not observed")
			}

			switch kind {
			case "cleanup":
				if err != nil || !result.Published {
					t.Fatalf("import: %+v %v", result, err)
				}
			case durabilityKind:
				if !errors.Is(err, state.ErrDurability) || !result.Published ||
					!strings.Contains(err.Error(), "VM is visible") ||
					len(result.DroppedHosts) != 2 {
					t.Fatalf("durability: %+v %v", result, err)
				}

				if err := os.Chmod(root, 0o700); err != nil {
					t.Fatal(err)
				}

				if _, err := s.Read("target"); err != nil {
					t.Fatal(err)
				}
			case collisionKind:
				if !errors.Is(err, os.ErrExist) || result.Published || len(result.DroppedHosts) != 0 {
					t.Fatalf("collision: %+v %v", result, err)
				}

				entries, err := os.ReadDir(filepath.Join(root, "target"))
				if err != nil || len(entries) != 0 {
					t.Fatalf("winner changed: %v %v", entries, err)
				}
			default:
				if err == nil || result.Published || len(result.DroppedHosts) != 0 {
					t.Fatalf("publication failure: %+v %v", result, err)
				}

				if kind == cancelKind && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel: %v", err)
				}

				assertImportAbsent(t, s, "target")
			}

			if _, err := os.Stat(abandoned); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("same-name abandoned stage remains: %v", err)
			}

			if _, err := os.Stat(unrelated); err != nil {
				t.Fatalf("unrelated stage removed: %v", err)
			}

			lock, err := s.Lock("target")
			if err != nil {
				t.Fatalf("lock retained: %v", err)
			}

			lock.Close()
		})
	}
}

func TestImportRejectsZeroCorruption(t *testing.T) {
	t.Parallel()
	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)

	source, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()

	decoder, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()

	corrupted := filepath.Join(t.TempDir(), "corrupted.zst")

	output, err := os.Create(corrupted)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	encoder, err := zstd.NewWriter(output, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}

	reader, writer := tar.NewReader(decoder), tar.NewWriter(encoder)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}

		if header.Name == archiveDiskName {
			var first [1]byte
			if _, err := io.ReadFull(reader, first[:]); err != nil || first[0] != 0 {
				t.Fatalf("expected leading zero: %v %v", first, err)
			}

			if _, err := writer.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := io.Copy(writer, reader); err != nil {
			t.Fatal(err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}

	if err := output.Close(); err != nil {
		t.Fatal(err)
	}

	s := importStore(t)

	result, err := s.Import(t.Context(), corrupted, "corrupted")
	if err == nil || !strings.Contains(err.Error(), "digest") || result.Published || len(result.DroppedHosts) != 0 {
		t.Fatalf("corruption: %+v %v", result, err)
	}

	assertImportAbsent(t, s, "corrupted")
}

func TestImportConfigVerification(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*vm.Config)
	}{
		{"different disk size", func(c *vm.Config) { c.DiskGiB = 2 }},
		{"overflow disk size", func(c *vm.Config) { c.DiskGiB = 1 << 40 }},
		{"invalid credential", func(c *vm.Config) { c.Credentials[0].Host = "*.example" }},
		{"duplicate credential", func(c *vm.Config) { c.Credentials = append(c.Credentials, c.Credentials[0]) }},
		{"invalid cpus", func(c *vm.Config) { c.CPUs = 0 }},
		{"wrong architecture", func(c *vm.Config) {
			c.Arch = archiveTestAMD64
			if runtime.GOARCH == archiveTestAMD64 {
				c.Arch = "arm64"
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := importConfig()
			tc.change(&c)

			data, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}

			digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("disk")))

			manifest, err := json.Marshal(archiveManifest{
				Version: 1, BootABI: 1, Arch: runtime.GOARCH,
				Config: archiveFile{Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
				Disk:   archiveFile{Size: 1 << 30, SHA256: digest},
			})
			if err != nil {
				t.Fatal(err)
			}

			if _, err := verifyImport(
				archiveContents{manifestData: manifest, configData: data, diskSize: 1 << 30, diskDigest: digest},
			); err == nil {
				t.Fatal("invalid original config accepted")
			}
		})
	}
}
