package vmstore_test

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
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func exportFixture(t *testing.T) (vmstore.Store, []byte) {
	t.Helper()
	s := newStore(t)
	c := config()
	c.DiskGiB = 1
	c.Autostart = true

	c.Credentials = []vm.Credential{{Host: "example.test", Secret: "metadata-only"}}
	if err := s.Create("alpha", c, noInstall); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(s.State, "vms", "alpha", "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	data = append([]byte(" \n"), data...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	disk, err := os.OpenFile(filepath.Join(s.State, "vms", "alpha", "disk.raw"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	for _, offset := range []int64{17, 1 << 29, (1 << 30) - 7} {
		if _, err := disk.WriteAt([]byte("payload"), offset); err != nil {
			t.Fatal(err)
		}
	}

	return s, data
}

func TestExportStoppedVM(t *testing.T) {
	t.Parallel()
	s, wantConfig := exportFixture(t)
	filename := filepath.Join(t.TempDir(), "vm.tar.zst")
	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Export(t.Context(), "alpha", filename); !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("held lock: %v", err)
	}

	lock.Close()

	if err := s.Export(t.Context(), "alpha", filename); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filename)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode: %v %v", info, err)
	}

	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	decoder, err := zstd.NewReader(file, zstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()

	reader := tar.NewReader(decoder)

	var (
		names    []string
		manifest struct {
			Version int    `json:"version"`
			BootABI int    `json:"boot_abi"`
			Arch    string `json:"arch"`
			Config  struct {
				Size   int64  `json:"size"`
				SHA256 string `json:"sha256"`
			} `json:"config"`
			Disk struct {
				Size   int64  `json:"size"`
				SHA256 string `json:"sha256"`
			} `json:"disk"`
		}
		diskDigest string
	)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		names = append(names, header.Name)
		if header.Typeflag != tar.TypeReg {
			t.Fatalf("nonregular member: %+v", header)
		}

		switch header.Name {
		case "vm.json":
			data, err := io.ReadAll(reader)
			if err != nil || !bytes.Equal(data, wantConfig) {
				t.Fatalf("config changed: %q, %v", data, err)
			}
		case "disk.raw":
			hash := sha256.New()

			size, err := io.Copy(hash, reader)
			if err != nil || size != 1<<30 {
				t.Fatalf("disk size = %d, %v", size, err)
			}

			diskDigest = fmt.Sprintf("sha256:%x", hash.Sum(nil))
		case "manifest.json":
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}

			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}

	if !slices.Equal(names, []string{"vm.json", "disk.raw", "manifest.json"}) {
		t.Fatalf("members: %v", names)
	}

	source, err := os.Open(filepath.Join(s.State, "vms", "alpha", "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, source); err != nil {
		t.Fatal(err)
	}

	if diskDigest != fmt.Sprintf("sha256:%x", hash.Sum(nil)) || manifest.Disk.SHA256 != diskDigest ||
		manifest.Disk.Size != 1<<30 || manifest.Config.Size != int64(len(wantConfig)) ||
		manifest.Config.SHA256 != fmt.Sprintf("sha256:%x", sha256.Sum256(wantConfig)) ||
		manifest.Version != 1 || manifest.BootABI != 1 || manifest.Arch != runtime.GOARCH {
		t.Fatalf("manifest mismatch: %+v, disk digest %s", manifest, diskDigest)
	}
}

func TestExportNoReplace(t *testing.T) {
	const (
		fileKind        = "file"
		danglingSymlink = "dangling symlink"
	)

	t.Parallel()

	for _, kind := range []string{fileKind, "symlink", danglingSymlink, "directory"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			target := filepath.Join(root, "target")
			filename := filepath.Join(root, "archive")

			if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
				t.Fatal(err)
			}

			switch kind {
			case fileKind:
				if err := os.WriteFile(filename, []byte("keep me"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink", danglingSymlink:
				link := target
				if kind == danglingSymlink {
					link += "-absent"
				}

				if err := os.Symlink(link, filename); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(filename, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			before, err := os.Lstat(filename)
			if err != nil {
				t.Fatal(err)
			}

			local, _ := exportFixture(t)
			if err := local.Export(t.Context(), "alpha", filename); !errors.Is(err, os.ErrExist) {
				t.Fatalf("collision: %v", err)
			}

			after, err := os.Lstat(filename)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("destination replaced: %v", err)
			}

			data, err := os.ReadFile(target)
			if err != nil || string(data) != "keep me" {
				t.Fatalf("symlink target changed: %q %v", data, err)
			}

			if kind == fileKind {
				data, err = os.ReadFile(filename)
				if err != nil || string(data) != "keep me" {
					t.Fatalf("destination changed: %q %v", data, err)
				}
			}

			assertNoExportTemps(t, root)
		})
	}
}

func TestExportRejectsUnsafeSource(t *testing.T) {
	const (
		shortDisk   = "short disk"
		longDisk    = "long disk"
		largeConfig = "large config"
	)

	t.Parallel()

	for _, kind := range []string{
		"config symlink", "disk symlink", "config fifo", "disk fifo", "config public",
		"disk public", shortDisk, longDisk, largeConfig, "invalid config", "public directory",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s, originalConfig := exportFixture(t)
			dir := filepath.Join(s.State, "vms", "alpha")

			path := filepath.Join(dir, "vm.json")
			if strings.HasPrefix(kind, "disk") || kind == shortDisk || kind == longDisk {
				path = filepath.Join(dir, "disk.raw")
			}

			switch kind {
			case "config symlink", "disk symlink":
				if err := os.Rename(path, path+"-real"); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(path+"-real", path); err != nil {
					t.Fatal(err)
				}
			case "config fifo", "disk fifo":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}

				if err := unix.Mkfifo(path, 0o600); err != nil {
					t.Fatal(err)
				}
			case "config public", "disk public":
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			case shortDisk, longDisk:
				size := int64(1<<30) - 1
				if kind == longDisk {
					size += 2
				}

				if err := os.Truncate(path, size); err != nil {
					t.Fatal(err)
				}
			case largeConfig:
				if err := os.WriteFile(
					path,
					append(originalConfig, bytes.Repeat([]byte(" "), (1<<20)+1-len(originalConfig))...),
					0o600,
				); err != nil {
					t.Fatal(err)
				}
			case "invalid config":
				if err := os.WriteFile(path, []byte(`{"unknown":true}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "public directory":
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			root := t.TempDir()

			filename := filepath.Join(root, "archive")

			err := s.Export(t.Context(), "alpha", filename)
			if err == nil {
				t.Fatal("unsafe source exported")
			}

			if kind == largeConfig && !strings.Contains(err.Error(), "exceeds 1 MiB") {
				t.Fatalf("oversized valid config lost size error: %v", err)
			}

			if _, err := os.Lstat(filename); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("archive published: %v", err)
			}

			assertNoExportTemps(t, root)
		})
	}
}

func TestExportCanceled(t *testing.T) {
	t.Parallel()
	s, _ := exportFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	root := t.TempDir()

	filename := filepath.Join(root, "archive")
	if err := s.Export(ctx, "alpha", filename); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}

	if _, err := os.Lstat(filename); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive published: %v", err)
	}

	assertNoExportTemps(t, root)
}

func assertNoExportTemps(t *testing.T, root string) {
	t.Helper()

	entries, err := filepath.Glob(filepath.Join(root, ".sbxr-export-*"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary files remain: %v, %v", entries, err)
	}
}

func TestExportDuringCopy(t *testing.T) {
	const (
		collision     = "collision"
		canceled      = "cancel"
		grown         = "grow"
		directorySync = "directory sync"
		movedParent   = "moved parent"
	)

	t.Parallel()

	for _, kind := range []string{collision, canceled, "shrink", grown, directorySync, movedParent} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			if kind == directorySync {
				requireDirectoryReadPermission(t)
			}

			s, _ := exportFixture(t)
			root := t.TempDir()
			filename := filepath.Join(root, "archive")
			command, _, resultPath, control := pausedExport(t, s, root)

			switch kind {
			case collision:
				competitor, err := os.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					t.Fatal(err)
				}

				if _, err := competitor.WriteString("concurrent winner"); err != nil {
					t.Fatal(err)
				}

				if err := competitor.Close(); err != nil {
					t.Fatal(err)
				}
			case canceled:
				if err := control.Close(); err != nil {
					t.Fatal(err)
				}
			case "shrink", grown:
				size := int64(0)
				if kind == grown {
					size = (1 << 30) + 1
				}

				if err := os.Truncate(filepath.Join(s.State, "vms", "alpha", "disk.raw"), size); err != nil {
					t.Fatal(err)
				}
			case movedParent:
				moved := root + ".moved"
				if err := os.Rename(root, moved); err != nil {
					t.Fatal(err)
				}

				if err := os.Mkdir(root, 0o700); err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() { _ = os.RemoveAll(moved) })

				root = moved
				filename = filepath.Join(root, "archive")
			case directorySync:
				t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

				if err := os.Chmod(root, 0o300); err != nil {
					t.Fatal(err)
				}
			}

			result := resumeExport(t, command, resultPath)
			if kind == directorySync || kind == movedParent {
				if err := os.Chmod(root, 0o700); err != nil {
					t.Fatal(err)
				}

				if result.Message != "" {
					t.Fatalf("sync of pinned parent failed: %+v", result)
				}

				if _, err := os.Stat(filename); err != nil {
					t.Fatal(err)
				}
			} else if result.Message == "" {
				t.Fatal("copy mutation succeeded")
			}

			switch kind {
			case collision:
				if !result.Exists {
					t.Fatalf("publication collision: %+v", result)
				}

				data, err := os.ReadFile(filename)
				if err != nil || string(data) != "concurrent winner" {
					t.Fatalf("winner changed: %q, %v", data, err)
				}
			case canceled:
				if !result.Canceled {
					t.Fatalf("cancellation: %+v", result)
				}
			}

			if kind != collision && kind != directorySync && kind != movedParent {
				if _, err := os.Lstat(filename); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("partial archive published: %v", err)
				}
			}

			assertNoExportTemps(t, root)

			lock, err := s.Lock("alpha")
			if err != nil {
				t.Fatalf("lock retained: %v", err)
			}

			lock.Close()
		})
	}
}

func TestExportPrivateMode(t *testing.T) {
	if os.Getenv("SBXR_TEST_EXPORT_UMASK") == "1" {
		s, _ := exportFixture(t)
		filename := filepath.Join(t.TempDir(), "archive")
		previous := unix.Umask(0o777)
		err := s.Export(t.Context(), "alpha", filename)

		unix.Umask(previous)

		if err != nil {
			t.Fatal(err)
		}

		info, err := os.Stat(filename)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("archive mode: %v, %v", info, err)
		}

		return
	}

	t.Parallel()
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExportPrivateMode$")

	command.Env = append(os.Environ(), "SBXR_TEST_EXPORT_UMASK=1")

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("private-mode child: %v\n%s", err, output)
	}
}

func TestExportDestinationPaths(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"symlink parent", "long basename"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s, _ := exportFixture(t)
			root := t.TempDir()
			filename := filepath.Join(root, strings.Repeat("x", 255))
			expected := filename

			if kind == "symlink parent" {
				other := t.TempDir()
				for _, dir := range []string{"child", "destination"} {
					if err := os.Mkdir(filepath.Join(other, dir), 0o700); err != nil {
						t.Fatal(err)
					}
				}

				if err := os.Symlink(filepath.Join(other, "child"), filepath.Join(root, "link")); err != nil {
					t.Fatal(err)
				}

				filename = root + "/link/../destination/archive"
				expected = filepath.Join(other, "destination", "archive")
			}

			if err := s.Export(t.Context(), "alpha", filename); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Stat(expected); err != nil {
				t.Fatalf("archive missing from OS-resolved destination: %v", err)
			}
		})
	}
}

func TestExportCleanupFailure(t *testing.T) {
	t.Parallel()
	s, _ := exportFixture(t)
	root := t.TempDir()

	probe := filepath.Join(root, "probe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}

	probeErr := os.Remove(probe)

	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if probeErr == nil {
		t.Skip("process bypasses directory write permissions")
	}

	if !errors.Is(probeErr, os.ErrPermission) {
		t.Fatal(probeErr)
	}

	if err := os.Remove(probe); err != nil {
		t.Fatal(err)
	}

	command, temp, resultPath, control := pausedExport(t, s, root)
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}

	if err := control.Close(); err != nil {
		t.Fatal(err)
	}

	result := resumeExport(t, command, resultPath)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if !result.Canceled || !result.Permission || !strings.Contains(result.Message, temp) {
		t.Fatalf("cleanup error lost primary error, permission failure or path %s: %+v", temp, result)
	}

	if err := os.Remove(temp); err != nil {
		t.Fatalf("retained temp missing: %v", err)
	}
}

type exportProcessResult struct {
	Message                      string
	Canceled, Permission, Exists bool
}

func TestExportProcess(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_TEST_EXPORT_PROCESS") != "1" {
		return
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)

		cancel()
	}()

	s := vmstore.Store{State: os.Getenv("SBXR_TEST_EXPORT_STATE")}
	err := s.Export(ctx, "alpha", os.Getenv("SBXR_TEST_EXPORT_DESTINATION"))

	result := exportProcessResult{
		Canceled: errors.Is(
			err,
			context.Canceled,
		),
		Permission: errors.Is(err, os.ErrPermission),
		Exists:     errors.Is(err, os.ErrExist),
	}
	if err != nil {
		result.Message = err.Error()
	}

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(os.Getenv("SBXR_TEST_EXPORT_RESULT"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func pausedExport(t *testing.T, s vmstore.Store, root string) (*exec.Cmd, string, string, io.WriteCloser) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	resultPath := filepath.Join(t.TempDir(), "result.json")
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExportProcess$")

	command.Env = append(os.Environ(), "SBXR_TEST_EXPORT_PROCESS=1", "SBXR_TEST_EXPORT_STATE="+s.State,
		"SBXR_TEST_EXPORT_DESTINATION="+filepath.Join(root, "archive"), "SBXR_TEST_EXPORT_RESULT="+resultPath)

	control, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = control.Close() })

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = command.Process.Kill()
		if command.ProcessState == nil {
			_ = command.Wait()
		}
	})

	var temp string
	for temp == "" {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}

		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".sbxr-export-") {
				temp = filepath.Join(root, entry.Name())
			}
		}

		if _, err := os.Stat(resultPath); err == nil {
			t.Fatal("export finished before pause")
		}

		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}

		runtime.Gosched()
	}

	if err := command.Process.Signal(unix.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	var status unix.WaitStatus
	if _, err := unix.Wait4(command.Process.Pid, &status, unix.WUNTRACED, nil); err != nil {
		t.Fatal(err)
	}

	if status.Exited() || status.Signaled() {
		t.Fatalf("export process did not stop: %v", status)
	}

	if _, err := os.Stat(temp); err != nil {
		t.Fatalf("staging file disappeared before pause: %v", err)
	}

	if _, err := os.Stat(filepath.Join(root, "archive")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("export published before pause: %v", err)
	}

	return command, temp, resultPath, control
}

func resumeExport(t *testing.T, command *exec.Cmd, resultPath string) exportProcessResult {
	t.Helper()

	if err := command.Process.Signal(unix.SIGCONT); err != nil {
		t.Fatal(err)
	}

	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}

	var result exportProcessResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}

	return result
}

func requireDirectoryReadPermission(t *testing.T) {
	t.Helper()

	root := t.TempDir()
	if err := os.Chmod(root, 0o300); err != nil {
		t.Fatal(err)
	}

	file, openErr := os.Open(root)
	if file != nil {
		file.Close()
	}

	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if openErr == nil {
		t.Skip("process bypasses directory read permissions")
	}

	if !errors.Is(openErr, os.ErrPermission) {
		t.Fatal(openErr)
	}
}
