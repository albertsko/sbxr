package vm_test

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestArchiveMetadataRoundTrip(t *testing.T) {
	t.Parallel()
	host := fixture.NewVMWithoutDaemon(t)
	daemon := fixture.StartDaemon(t, host)
	host.StopOnCleanup(t, "metadata")
	ref, closeRegistry := fixture.MetadataImage(t)
	t.Cleanup(closeRegistry)

	host.MustRun(t, "vm", "create", "metadata", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.MustRun(t, "vm", "start", "metadata")
	assertArchiveMetadata(t, host, "metadata")

	archive := filepath.Join(t.TempDir(), "metadata.tar.zst")
	if output, err := fixture.ArchiveCommand(t, host, "vm", "export", "metadata", archive); err == nil {
		t.Fatalf("running export succeeded: %s", output)
	}

	if _, err := os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("running export published a file: %v", err)
	}

	host.MustRun(t, "vm", "stop", "metadata")

	store := vmstore.Store{State: host.State, Cache: "", Run: host.Runtime(t)}

	source, err := store.Read("metadata")
	if err != nil {
		t.Fatal(err)
	}

	source.Autostart = true
	source.Credentials = []vm.Credential{{
		Host: "api.example", Header: "Authorization", Template: "Bearer {secret}", Secret: "synthetic",
	}}
	source.Image.Config.Env = []string{"TASK8_ENV=archived"}
	source.Image.Config.WorkingDir = "/metadata"
	lock, err := store.Lock("metadata")
	if err != nil {
		t.Fatal(err)
	}

	err = store.SavePorts("metadata", source)
	_ = lock.Close()

	if err != nil {
		t.Fatal(err)
	}

	wantDigest := archiveDiskDigest(t, filepath.Join(host.State, "vms", "metadata", "disk.raw"))
	runArchive(t, host, "vm", "export", "metadata", archive)

	output := runArchive(t, host, "vm", "import", archive, "restored")
	if !strings.Contains(output, "Dropped credential rule for api.example;") {
		t.Fatalf("missing dropped-host diagnostic: %s", output)
	}

	restoredDisk := filepath.Join(host.State, "vms", "restored", "disk.raw")
	if got := archiveDiskDigest(t, restoredDisk); got != wantDigest {
		t.Fatalf("restored disk digest = %x, want %x", got, wantDigest)
	}

	imported, err := store.Read("restored")
	if err != nil {
		t.Fatal(err)
	}

	if imported.Autostart || len(imported.Credentials) != 0 {
		t.Fatalf("unsafe imported config: %+v", imported)
	}

	source.Autostart = false

	source.Credentials = []vm.Credential{}
	if !reflect.DeepEqual(imported, source) {
		t.Fatalf("persisted configuration changed: got %+v, want %+v", imported, source)
	}

	collisionArchive := differentMetadataArchive(t, host, store, source)
	if output, err := fixture.ArchiveCommand(t, host, "vm", "import", collisionArchive, "restored"); err == nil {
		t.Fatalf("duplicate import succeeded: %s", output)
	}

	afterDuplicate, err := store.Read("restored")
	if err != nil || !reflect.DeepEqual(afterDuplicate, imported) || archiveDiskDigest(t, restoredDisk) != wantDigest {
		t.Fatalf("duplicate import damaged destination: %+v %v", afterDuplicate, err)
	}

	closeRegistry()

	removed := false

	for _, item := range host.Env {
		if cache, ok := strings.CutPrefix(item, "XDG_CACHE_HOME="); ok {
			if err := os.RemoveAll(cache); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("OCI cache remains: %v", err)
			}

			removed = true
		}
	}

	if !removed {
		t.Fatal("missing XDG_CACHE_HOME in fixture env")
	}

	host.MustRun(t, "vm", "rm", "metadata")

	if err := daemon.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for daemon.Signal(syscall.Signal(0)) == nil {
		if time.Now().After(deadline) {
			t.Fatal("private daemon did not exit")
		}

		time.Sleep(10 * time.Millisecond)
	}

	fixture.StartDaemon(t, host)
	host.StopOnCleanup(t, "restored")

	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		assertArchiveStopped(t, host, "restored")
		time.Sleep(50 * time.Millisecond)
	}

	host.MustRun(t, "vm", "start", "restored")
	assertArchiveMetadata(t, host, "restored")

	for _, path := range []string{"/etc/hostname", "/proc/sys/kernel/hostname"} {
		hostname := host.MustRun(t, "vm", "exec", "restored", "--", "/workload", "read", path)
		if strings.TrimSpace(hostname) != "restored" {
			t.Fatalf("imported hostname at %s: %q", path, hostname)
		}
	}

	process := host.MustRun(t, "vm", "exec", "restored", "--", "/workload", "process")
	if process != "archived|123|456|/metadata" {
		t.Fatalf("imported workload configuration: %q", process)
	}

	host.MustRun(t, "vm", "stop", "restored")
}

func assertArchiveMetadata(t *testing.T, host fixture.VM, name string) {
	t.Helper()

	output := host.MustRun(t, "vm", "exec", name, "--", "/workload", "metadata")
	if !strings.Contains(output, "METADATA OK") {
		t.Fatalf("%s metadata: %s", name, output)
	}
}

func assertArchiveStopped(t *testing.T, host fixture.VM, name string) {
	t.Helper()

	output := host.MustRun(t, "vm", "ls", "--json")

	var entries []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(output), &entries); err != nil {
		t.Fatalf("decode VM inventory: %v\n%s", err, output)
	}

	for _, entry := range entries {
		if entry.Name != name {
			continue
		}

		if entry.State != "stopped" {
			t.Fatalf("import started without explicit start: %+v", entry)
		}

		return
	}

	t.Fatalf("import %q missing from inventory: %s", name, output)
}

func differentMetadataArchive(t *testing.T, host fixture.VM, store vmstore.Store, config vm.Config) string {
	t.Helper()

	config.Image.Config.Env = []string{"TASK8_ENV=collision"}
	lock, err := store.Lock("metadata")
	if err != nil {
		t.Fatal(err)
	}

	if err := store.SavePorts("metadata", config); err != nil {
		_ = lock.Close()

		t.Fatal(err)
	}

	disk, err := os.OpenFile(filepath.Join(host.State, "vms", "metadata", "disk.raw"), os.O_WRONLY, 0)
	if err != nil {
		_ = lock.Close()

		t.Fatal(err)
	}

	_, err = disk.WriteAt([]byte("different archive disk"), 0)
	err = errors.Join(err, disk.Close())
	_ = lock.Close()

	if err != nil {
		t.Fatal(err)
	}

	archive := filepath.Join(t.TempDir(), "collision.tar.zst")
	runArchive(t, host, "vm", "export", "metadata", archive)

	return archive
}

func runArchive(t *testing.T, host fixture.VM, args ...string) string {
	t.Helper()

	output, err := fixture.ArchiveCommand(t, host, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, output)
	}

	return output
}

func archiveDiskDigest(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatal(err)
	}

	return [sha256.Size]byte(digest.Sum(nil))
}
