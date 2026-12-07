package vm_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestArchiveSparse64GiB(t *testing.T) {
	t.Parallel()
	host := fixture.NewVMWithoutDaemon(t)
	store := vmstore.Store{State: host.State, Cache: "", Run: host.Runtime(t)}
	config := vm.DefaultConfig(vm.Image{
		Ref: "sparse.invalid/fixture", Digest: "sha256:" + strings.Repeat("a", 64),
		Config: vm.ImageConfig{Entrypoint: nil, Cmd: nil, Env: nil, WorkingDir: "", User: "", StopSignal: ""},
	}, runtime.GOARCH)

	const logical = int64(64) << 30

	offsets := []int64{0, logical / 2, logical - 4096}
	sentinel := bytes.Repeat([]byte{0xa5}, 4096)

	if err := store.Create("sparse", config, func(stage string, _ *os.File) error {
		file, err := os.OpenFile(filepath.Join(stage, "disk.raw"), os.O_WRONLY, 0)
		if err != nil {
			return fmt.Errorf("open sparse fixture: %w", err)
		}
		defer file.Close()

		for _, offset := range offsets {
			if _, err := file.WriteAt(sentinel, offset); err != nil {
				return fmt.Errorf("write sentinel: %w", err)
			}
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(host.State, "vms", "sparse", "disk.raw")
	wantDigest := archiveDiskDigest(t, source)
	beforeAllocated := archiveAllocation(t, source, logical)
	archive := filepath.Join(t.TempDir(), "sparse.tar.zst")
	start := time.Now()

	runArchive(t, host, "vm", "export", "sparse", archive)

	exportElapsed := time.Since(start)
	start = time.Now()

	runArchive(t, host, "vm", "import", archive, "restored")

	importElapsed := time.Since(start)
	restored := filepath.Join(host.State, "vms", "restored", "disk.raw")

	afterAllocated := archiveAllocation(t, restored, logical)
	if afterAllocated >= 1<<30 {
		t.Fatalf("restored allocation = %d, want below 1 GiB", afterAllocated)
	}

	if got := archiveDiskDigest(t, restored); got != wantDigest {
		t.Fatalf("logical digest = %x, want %x", got, wantDigest)
	}

	file, err := os.Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	for _, offset := range offsets {
		got := make([]byte, len(sentinel))
		if _, err := file.ReadAt(got, offset); err != nil || !bytes.Equal(got, sentinel) {
			t.Fatalf("sentinel at %d: %x %v", offset, got, err)
		}
	}

	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}

	var filesystem syscall.Statfs_t
	if err := syscall.Statfs(restored, &filesystem); err != nil {
		t.Fatal(err)
	}

	fsType := fmt.Sprintf("0x%x", filesystem.Type)

	fsName := "unknown"
	if fsType == "0x1a" {
		fsName = "APFS"
	}

	if runtime.GOOS == "linux" {
		output, err := exec.CommandContext(t.Context(), "df", "-T", restored).Output()
		if err != nil {
			t.Fatalf("identify test filesystem: %v", err)
		}

		lines := strings.Split(strings.TrimSpace(string(output)), "\n")

		fields := strings.Fields(lines[len(lines)-1])
		if len(fields) < 2 {
			t.Fatalf("unexpected df output: %s", output)
		}

		fsName = fields[1]
	}

	if fsName != "APFS" && fsName != "ext4" {
		t.Log("APFS/ext4 filesystem gate pending on this host")
	}

	t.Logf(
		"platform=%s/%s filesystem=%s(%s) logical=%d archive=%d "+
			"allocated_before=%d allocated_after=%d export=%s import=%s",
		runtime.GOOS,
		runtime.GOARCH,
		fsName,
		fsType,
		logical,
		info.Size(),
		beforeAllocated,
		afterAllocated,
		exportElapsed,
		importElapsed,
	)
}

func archiveAllocation(t *testing.T, path string, wantSize int64) int64 {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Size() != wantSize {
		t.Fatalf("logical disk size = %d, want %d (stat=%T)", info.Size(), wantSize, info.Sys())
	}

	return stat.Blocks * 512
}
