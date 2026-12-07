package vmstore_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

func TestCreateIsAtomic(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	interrupted := errors.New("installer interrupted")

	err := s.Create("alpha", config(), func(string, *os.File) error { return interrupted })
	if !errors.Is(err, interrupted) {
		t.Fatalf("Create = %v, want interrupted install", err)
	}

	names, err := s.Names()
	if err != nil || len(names) != 0 {
		t.Fatalf("Names = %v, %v, want empty", names, err)
	}

	err = s.Create("alpha", config(), noInstall)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(s.State, "vms", "alpha", "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Size() != 64<<30 {
		t.Fatalf("disk size = %d, want 64 GiB", info.Size())
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Blocks*512 >= info.Size() {
		t.Fatal("disk is not sparse")
	}

	names, err = s.Names()
	if err != nil || len(names) != 1 || names[0] != "alpha" {
		t.Fatalf("Names = %v, %v", names, err)
	}

	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if err := s.Remove("alpha"); !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("Remove = %v, want busy", err)
	}

	after, err := os.Stat(filepath.Join(s.State, "vms", "alpha", "disk.raw"))
	if err != nil || !os.SameFile(info, after) {
		t.Fatalf("locked disk changed: %v", err)
	}
}

func newStore(t *testing.T) vmstore.Store {
	t.Helper()
	root := t.TempDir()

	return vmstore.Store{
		State: filepath.Join(root, "state"),
		Cache: filepath.Join(root, "cache"),
		Run:   "/tmp/sbxr-store-test",
	}
}

func config() vm.Config {
	return vm.DefaultConfig(
		vm.Image{Ref: "example.test/workload:latest", Digest: "sha256:" + strings.Repeat("a", 64)},
		runtime.GOARCH,
	)
}

func TestCreateOwnsLock(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	err := s.Create("alpha", config(), func(_ string, lock *os.File) error {
		if lock == nil {
			t.Fatal("installer received no lock")
		}

		if _, err := lock.Stat(); err != nil {
			t.Fatal(err)
		}

		if err := s.Create("alpha", config(), noInstall); !errors.Is(err, vmstore.ErrBusy) {
			t.Fatalf("competing Create = %v", err)
		}

		if err := s.Remove("alpha"); !errors.Is(err, vmstore.ErrBusy) {
			t.Fatalf("competing Remove = %v", err)
		}

		names, err := s.Names()
		if err != nil || len(names) != 0 {
			t.Fatalf("install exposed stage: %v, %v", names, err)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	released, err := s.Lock("alpha")
	if err != nil {
		t.Fatalf("Lock immediately after Create = %v", err)
	}

	if err := released.Close(); err != nil {
		t.Fatal(err)
	}

	before, err := os.Stat(filepath.Join(s.State, "locks", "alpha.lock"))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Remove("alpha"); err != nil {
		t.Fatal(err)
	}

	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	after, err := lock.Stat()
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("lock inode changed after Remove: %v", err)
	}
}

func noInstall(string, *os.File) error { return nil }

func TestMetadataRoundTrip(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	want := config()
	want.Autostart = true

	want.Image.Config = vm.ImageConfig{
		Entrypoint: []string{"/bin/sh"},
		Cmd:        []string{"-c", "echo hello"},
		Env:        []string{"A=B"},
		WorkingDir: "/work",
		User:       "1000:1000",
		StopSignal: "SIGTERM",
	}
	if err := s.Create("alpha", want, noInstall); err != nil {
		t.Fatal(err)
	}

	got, err := s.Read("alpha")
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Read = %+v, want %+v", got, want)
	}

	for _, path := range []string{
		filepath.Join(s.State, "vms", "alpha", "vm.json"),
		filepath.Join(s.State, "vms", "alpha", "disk.raw"),
		filepath.Join(s.State, "locks", "alpha.lock"),
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("private file %s: %v, %v", path, info, err)
		}
	}
}

func TestReadRejectsUnknownFields(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	if err := s.Create("alpha", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(s.State, "vms", "alpha", "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	data = append([]byte(`{"unknown":true,`), data[1:]...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read("alpha"); err == nil {
		t.Fatal("unknown config field accepted")
	}
}

func TestCreateValidatesBeforeInstall(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	c := config()
	c.CPUs = 256
	called := false

	err := s.Create("alpha", c, func(string, *os.File) error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("invalid Create = %v, installer called = %v", err, called)
	}
}

func TestReadValidatesEdits(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	if err := s.Create("alpha", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(s.State, "vms", "alpha", "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	data = []byte(strings.Replace(string(data), `"cpus":2`, `"cpus":256`, 1))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read("alpha"); err == nil {
		t.Fatal("invalid edited config accepted")
	}
}

func TestDuplicatePreservesDisk(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	if err := s.Create("alpha", config(), func(stage string, _ *os.File) error {
		f, err := os.OpenFile(filepath.Join(stage, "disk.raw"), os.O_WRONLY, 0)
		if err != nil {
			return fmt.Errorf("open fixture disk: %w", err)
		}
		defer f.Close()

		_, err = f.WriteAt([]byte("original"), 1024)
		if err != nil {
			return fmt.Errorf("write fixture disk: %w", err)
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	called := false

	err := s.Create("alpha", config(), func(string, *os.File) error { called = true; return nil })
	if !errors.Is(err, os.ErrExist) || called {
		t.Fatalf("duplicate Create = %v, installer called = %v", err, called)
	}

	f, err := os.Open(filepath.Join(s.State, "vms", "alpha", "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	data := make([]byte, 8)
	if _, err := f.ReadAt(data, 1024); err != nil {
		t.Fatal(err)
	}

	if string(data) != "original" {
		t.Fatalf("original disk changed: %q", data)
	}
}

func TestInvalidNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"", "..", "../escape", "a/b", "Upper", "a_b", "-a", "a-", strings.Repeat("a", 64)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			lock, err := s.Lock(name)
			if lock != nil {
				lock.Close()
			}

			if err == nil {
				t.Fatal("invalid name acquired lock")
			}

			if err := s.Create(name, config(), noInstall); err == nil {
				t.Fatal("invalid name created VM")
			}

			if _, err := s.Read(name); err == nil {
				t.Fatal("invalid name read VM")
			}

			if err := s.Remove(name); err == nil {
				t.Fatal("invalid name removed VM")
			}

			if _, err := os.Stat(s.State); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid name modified state: %v", err)
			}
		})
	}
}

func TestSymlinkName(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	if err := s.Create("original", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(s.State, "vms", "alias")
	if err := os.Symlink("original", alias); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Read("alias"); err == nil {
		t.Fatal("Read followed symlink name")
	}

	if err := s.Remove("alias"); err == nil {
		t.Fatal("Remove accepted symlink name")
	}

	if err := s.Create("alias", config(), noInstall); err == nil {
		t.Fatal("Create accepted symlink name")
	}

	if _, err := os.Lstat(alias); err != nil {
		t.Fatal("symlink was removed")
	}

	if _, err := s.Read("original"); err != nil {
		t.Fatal(err)
	}
}

func TestCleanAbandonedStages(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	root := filepath.Join(s.State, "vms")
	abandoned := filepath.Join(root, ".alpha.stage-abandoned")

	other := filepath.Join(root, ".alpha-other.stage-keep")
	for _, dir := range []string{abandoned, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	interrupted := errors.New("interrupted")

	err := s.Create("alpha", config(), func(stage string, _ *os.File) error {
		if _, err := os.Stat(abandoned); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("abandoned stage remains: %v", err)
		}

		if err := os.WriteFile(filepath.Join(stage, "install-progress"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(other) {
		t.Fatalf("stage cleanup: %v, %v", entries, err)
	}
}

func TestLockRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"symlink_file", "symlink_directory", "public_file", "public_directory"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)

			dir := filepath.Join(s.State, "locks")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(dir, "alpha.lock")

			switch kind {
			case "symlink_file":
				target := filepath.Join(s.State, "target")
				if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "symlink_directory":
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(t.TempDir(), dir); err != nil {
					t.Fatal(err)
				}
			case "public_file":
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			case "public_directory":
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			lock, err := s.Lock("alpha")
			if lock != nil {
				lock.Close()
			}

			if err == nil {
				t.Fatal("unsafe lock path accepted")
			}
		})
	}
}

func TestRuntimeSocketBoundary(t *testing.T) {
	t.Parallel()

	limit := 108
	if runtime.GOOS == "darwin" {
		limit = 104
	}

	for _, used := range []int{limit - 1, limit, limit + 1} {
		t.Run(fmt.Sprint(used), func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			s.Run = "/" + strings.Repeat("r", used-1-len("/vms/alpha/docker.sock")-1)

			err := s.Create("alpha", config(), noInstall)
			if (err != nil) != (used > limit) {
				t.Fatalf("socket using %d bytes including NUL: %v", used, err)
			}
		})
	}
}

func TestUnsafeVMPaths(t *testing.T) {
	const symlinkConfig = "symlink_config"

	t.Parallel()

	for _, kind := range []string{"symlink_root", "public_root", symlinkConfig} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			if err := s.Create("alpha", config(), noInstall); err != nil {
				t.Fatal(err)
			}

			root := filepath.Join(s.State, "vms")

			switch kind {
			case "symlink_root":
				if err := os.Rename(root, root+"-real"); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(root+"-real", root); err != nil {
					t.Fatal(err)
				}
			case "public_root":
				if err := os.Chmod(root, 0o755); err != nil {
					t.Fatal(err)
				}
			case symlinkConfig:
				path := filepath.Join(root, "alpha", "vm.json")
				if err := os.Rename(path, path+"-real"); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(path+"-real", path); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := s.Read("alpha"); err == nil {
				t.Fatal("unsafe metadata path accepted")
			}

			if kind != symlinkConfig {
				if err := s.Create("beta", config(), noInstall); err == nil {
					t.Fatal("unsafe root accepted by Create")
				}

				if err := s.Remove("alpha"); err == nil {
					t.Fatal("unsafe root accepted by Remove")
				}

				if _, err := s.Names(); err == nil {
					t.Fatal("unsafe root accepted by Names")
				}
			}
		})
	}
}

func TestStrictJSON(t *testing.T) {
	const nullJSON = "null"

	t.Parallel()

	for _, kind := range []string{
		"trailing_object", "trailing_text", "nested_unknown", "duplicate", nullJSON, "wrong_type",
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			if err := s.Create("alpha", config(), noInstall); err != nil {
				t.Fatal(err)
			}

			path := filepath.Join(s.State, "vms", "alpha", "vm.json")

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			raw := string(data)

			switch kind {
			case "trailing_object":
				raw += "{}"
			case "trailing_text":
				raw += "garbage"
			case "nested_unknown":
				raw = strings.Replace(raw, `"config":{`, `"config":{"unknown":true,`, 1)
			case "duplicate":
				raw = strings.Replace(raw, `"cpus":2`, `"cpus":2,"cpus":4`, 1)
			case nullJSON:
				raw = nullJSON
			case "wrong_type":
				raw = strings.Replace(raw, `"cpus":2`, `"cpus":"2"`, 1)
			}

			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := s.Read("alpha"); err == nil {
				t.Fatalf("accepted %s", kind)
			}
		})
	}
}

func TestNamesSorted(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	for _, name := range []string{"zeta", "a", "a-0", strings.Repeat("a", 63)} {
		if err := s.Create(name, config(), noInstall); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Mkdir(filepath.Join(s.State, "vms", ".hidden.stage-abandoned"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("zeta", filepath.Join(s.State, "vms", "alias")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"INVALID", "bad name", "-bad", strings.Repeat("x", 64)} {
		if err := os.Mkdir(filepath.Join(s.State, "vms", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	names, err := s.Names()
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(names, []string{"a", "a-0", strings.Repeat("a", 63), "zeta"}) {
		t.Fatalf("Names = %v", names)
	}
}

func TestRemoveCleansAbandonedStages(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	if err := s.Create("alpha", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	stage := filepath.Join(s.State, "vms", ".alpha.stage-abandoned")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := s.Remove("alpha"); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Remove retained abandoned stage: %v", err)
	}
}

func TestInheritedLockSurvivesParentClose(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	lock, err := s.Lock("alpha")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf ready; read line")
	cmd.ExtraFiles = []*os.File{lock}

	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	ready := make([]byte, 5)
	if _, err := io.ReadFull(output, ready); err != nil {
		t.Fatal(err)
	}

	if string(ready) != "ready" {
		t.Fatalf("child readiness = %q", ready)
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	competing, err := s.Lock("alpha")
	if competing != nil {
		competing.Close()
	}

	if !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("inherited lock did not survive parent close: %v", err)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = cmd.Wait()
	released, err := s.Lock("alpha")
	if err != nil {
		t.Fatalf("child death did not release lock: %v", err)
	}

	released.Close()
}

func TestInterruptedRemoveStaysUnpublished(t *testing.T) {
	t.Parallel()

	for _, operation := range []string{"remove", "create"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			s := newStore(t)
			if err := s.Create("alpha", config(), noInstall); err != nil {
				t.Fatal(err)
			}

			published := filepath.Join(s.State, "vms", "alpha")
			hidden := filepath.Join(s.State, "vms", ".alpha.removing")

			blocked := filepath.Join(published, "blocked")
			if err := os.Mkdir(blocked, 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(filepath.Join(blocked, "keep"), []byte("partial cleanup"), 0o600); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = os.Chmod(blocked, 0o700); _ = os.Chmod(filepath.Join(hidden, "blocked"), 0o700) })

			if err := os.Chmod(blocked, 0o500); err != nil {
				t.Fatal(err)
			}

			if err := s.Remove("alpha"); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("Remove = %v, want interrupted cleanup permission error", err)
			}

			names, err := s.Names()
			if err != nil || len(names) != 0 {
				t.Fatalf("interrupted removal still published: %v, %v", names, err)
			}

			if _, err := s.Read("alpha"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Read removed VM = %v", err)
			}

			if err := os.Chmod(filepath.Join(hidden, "blocked"), 0o700); err != nil {
				t.Fatal(err)
			}

			interrupted := errors.New("installer interrupted")

			if operation == "remove" {
				if err := s.Remove("alpha"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("retry Remove = %v", err)
				}
			} else {
				err := s.Create("alpha", config(), func(string, *os.File) error { return interrupted })
				if !errors.Is(err, interrupted) {
					t.Fatalf("retry Create = %v", err)
				}
			}

			if _, err := os.Stat(hidden); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cleanup directory remains: %v", err)
			}

			names, err = s.Names()
			if err != nil || len(names) != 0 {
				t.Fatalf("cleanup recovery republished VM: %v, %v", names, err)
			}
		})
	}
}

func TestPortOverrideCommit(t *testing.T) {
	t.Parallel()
	store := newStore(t)
	original := config()
	original.Autostart = true

	original.DNS.PrivateDomains = []string{"private.example"}
	if err := store.Create("ports", original, noInstall); err != nil {
		t.Fatal(err)
	}

	original, err := store.Read("ports")
	if err != nil {
		t.Fatal(err)
	}

	lock, err := store.Lock("ports")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	requested := original

	requested.Ports = []vm.Port{{HostAddr: "127.0.0.2", HostPort: 5353, GuestPort: 53, Proto: "udp"}}
	if err := store.SavePorts("ports", requested); err != nil {
		t.Fatal(err)
	}

	got, err := store.Read("ports")
	if err != nil || !reflect.DeepEqual(got, requested) {
		t.Fatalf("saved config = %+v, %v; want %+v", got, err, requested)
	}

	info, err := os.Stat(filepath.Join(store.State, "vms", "ports", "vm.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved permissions: %v %v", info, err)
	}

	requested.Ports = []vm.Port{}
	if err := store.SavePorts("ports", requested); err != nil {
		t.Fatal(err)
	}

	got, err = store.Read("ports")
	if err != nil || !reflect.DeepEqual(got, original) {
		t.Fatalf("cleared config = %+v, %v; want %+v", got, err, original)
	}

	requested.Ports = []vm.Port{{HostPort: 0, GuestPort: 80}}
	if err := store.SavePorts("ports", requested); err == nil {
		t.Fatal("invalid ports persisted")
	}

	got, err = store.Read("ports")
	if err != nil || !reflect.DeepEqual(got, original) {
		t.Fatalf("invalid override changed config: %+v %v", got, err)
	}
}

func TestSavePortsAtomicFailure(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if err := store.Create("ports", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	lock, err := store.Lock("ports")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	path := filepath.Join(store.State, "vms", "ports", "vm.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	requested := config()
	requested.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: 8080, GuestPort: 80, Proto: "tcp"}}

	err = store.SavePorts("ports", requested)
	if err == nil || !strings.Contains(err.Error(), "replace state file") ||
		strings.Contains(err.Error(), "durability uncertain") {
		t.Fatalf("atomic replacement failure = %v", err)
	}

	after, err := os.ReadFile(path + ".original")
	if err != nil || string(after) != string(before) {
		t.Fatalf("original config changed: %v", err)
	}

	entries, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".vm.json.tmp-*"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary state leaked: %v %v", entries, err)
	}
}

func TestReadDistinguishesMissingVMFromMissingConfig(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if err := store.Create("existing", config(), noInstall); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read("missing"); !errors.Is(err, vmstore.ErrNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing VM error=%v", err)
	}

	if err := os.Remove(filepath.Join(store.State, "vms", "existing", "vm.json")); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read("existing"); errors.Is(err, vmstore.ErrNotFound) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing config error=%v", err)
	}
}

func TestReadMissingVMRoot(t *testing.T) {
	t.Parallel()

	for _, stateExists := range []bool{false, true} {
		t.Run(fmt.Sprint(stateExists), func(t *testing.T) {
			t.Parallel()

			store := newStore(t)
			if stateExists {
				if err := os.Mkdir(store.State, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			_, err := store.Read("missing")
			if !errors.Is(err, vmstore.ErrNotFound) || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing VM root error=%v", err)
			}
		})
	}
}

func TestReadInvalidVMRoot(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if err := os.Mkdir(store.State, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(store.State, "vms"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read("missing"); err == nil || errors.Is(err, vmstore.ErrNotFound) {
		t.Fatalf("invalid VM root classified as missing: %v", err)
	}
}
