package secrets

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/platform/darwin/secretstore"
	"golang.org/x/sys/unix"
)

// TestMain relocates the test runner and pinned helper under a private, trusted parent.
func TestMain(m *testing.M) {
	if os.Getenv("SBXR_SECRETS_TEST_CHILD") == "1" {
		os.Exit(m.Run()) //nolint:forbidigo // TestMain must preserve the test runner exit code.
	}

	code := runSecretTestProcess()
	os.Exit(code) //nolint:forbidigo // Child cleanup has finished before propagating its result.
}

func runSecretTestProcess() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	root, err := os.MkdirTemp(home, ".sbxr-secrets-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(root)

	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	files := map[string]string{
		executable: filepath.Join(root, "bin", "secrets.test"),
		"../../../packaging/keychain-helper/v2/darwin-arm64/sbxr-keychain-helper": filepath.Join(
			root,
			"libexec",
			"sbxr",
			"sbxr-keychain-helper",
		),
	}
	for source, target := range files {
		data, err := os.ReadFile(source)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}

		if err := os.WriteFile(target, data, 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, filepath.Join(root, "bin", "secrets.test"), os.Args[1:]...)

	command.Env = append(os.Environ(), "SBXR_SECRETS_TEST_CHILD=1")
	command.Stdout = os.Stdout

	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return 1
	}

	return 0
}

func testStore(t *testing.T) *Store {
	t.Helper()
	keychain := filepath.Join(t.TempDir(), "test.keychain-db")
	password := "temporary-test-password"
	security(t, "create-keychain", "-p", password, keychain)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := exec.CommandContext(ctx, "/usr/bin/security", "delete-keychain", keychain).Run(); err != nil {
			t.Error(err)
		}
	})
	security(t, "set-keychain-settings", "-lut", "3600", keychain)
	security(t, "unlock-keychain", "-p", password, keychain)

	native, err := secretstore.Open(t.Context(), secretstore.Options{Namespace: namespace, KeychainPath: keychain})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { native.Close() })

	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}

	store.backend.native = native

	t.Cleanup(func() { store.Close() })

	return store
}

func security(t *testing.T, args ...string) {
	t.Helper()

	if output, err := exec.CommandContext(t.Context(), "/usr/bin/security", args...).CombinedOutput(); err != nil {
		t.Fatalf("temporary Keychain setup: %v: %s", err, output)
	}
}

func TestSecretIndexAndLock(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	if err := store.Set(t.Context(), "beta", []byte("distinctive-secret-marker")); err != nil {
		t.Fatal(err)
	}

	if err := store.Set(t.Context(), "alpha", []byte("another")); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(store.directory.Name(), "secrets.json"))
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != `["alpha","beta"]` || bytes.Contains(data, []byte("distinctive-secret-marker")) {
		t.Fatal("index is not a sorted names-only array")
	}

	for _, name := range []string{"secrets.lock", "secrets.json"} {
		info, err := os.Stat(filepath.Join(store.directory.Name(), name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("unsafe %s: %v", name, err)
		}
	}

	lock, err := store.lock()
	if err != nil {
		t.Fatal(err)
	}

	for _, err := range []error{
		store.Set(t.Context(), "alpha", []byte("replacement")),
		store.Remove(t.Context(), "alpha"),
	} {
		if err == nil || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("lock not enforced: %v", err)
		}
	}

	releaseLock(lock)
	// Reads must consult the provider even when the names-only index still lists the item.
	if err := store.backend.native.Delete(t.Context(), namespace, "alpha"); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), "alpha"); err == nil {
		t.Fatal("read reused removed value")
	}

	names, err := store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Fatal("Names fetched Keychain items")
	}

	if err := store.Remove(t.Context(), "alpha"); err != nil {
		t.Fatal(err)
	}
}

func TestSecretIndexPersistenceFailure(t *testing.T) {
	t.Parallel()

	const existingName = "existing"

	store := testStore(t)
	if err := store.Set(t.Context(), existingName, []byte("first")); err != nil {
		t.Fatal(err)
	}

	if err := store.directory.Chmod(0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { store.directory.Chmod(0o700) })

	err := store.Set(t.Context(), "new-token", []byte("distinctive-secret-marker"))
	if err == nil || !strings.Contains(err.Error(), "Keychain mutation succeeded") ||
		strings.Contains(err.Error(), "distinctive-secret-marker") {
		t.Fatalf("unsanitized persistence result: %v", err)
	}

	got, err := store.Read(t.Context(), "new-token")
	if err != nil || string(got) != "distinctive-secret-marker" {
		t.Fatalf("mutation did not succeed: %v", err)
	}

	names, err := store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{existingName}) {
		t.Fatalf("expected provider/index mismatch: %v, %v", names, err)
	}

	if err := store.directory.Chmod(0o700); err != nil {
		t.Fatal(err)
	}

	if err := store.Set(t.Context(), "new-token", []byte("repaired")); err != nil {
		t.Fatal(err)
	}

	names, err = store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{existingName, "new-token"}) {
		t.Fatalf("retry did not repair index: %v, %v", names, err)
	}

	if err := store.Remove(t.Context(), "new-token"); err != nil {
		t.Fatal(err)
	}

	names, err = store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{existingName}) {
		t.Fatal("remove did not preserve existing name")
	}
}

func TestSecretIndexRejectsInvalidFiles(t *testing.T) {
	t.Parallel()

	for _, data := range []string{
		`null`, `{}`, `["alpha","alpha"]`, `["Upper"]`, `["../escape"]`, `[1]`, `["a"] garbage`,
	} {
		t.Run(data, func(t *testing.T) {
			t.Parallel()

			store, err := Open(t.Context(), filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			if err := os.WriteFile(
				filepath.Join(store.directory.Name(), "secrets.json"),
				[]byte(data),
				0o600,
			); err != nil {
				t.Fatal(err)
			}

			if _, err := store.Names(t.Context()); err == nil {
				t.Fatal("accepted invalid index")
			}
		})
	}

	for _, kind := range []string{unsafeSymlink, unsafeFifo, unsafeDirectory, unsafeMode, unsafeHardlink} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			store, err := Open(t.Context(), filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			path := filepath.Join(store.directory.Name(), "secrets.json")

			switch kind {
			case unsafeSymlink:
				err = os.Symlink("missing", path)
			case unsafeFifo:
				err = unix.Mkfifo(path, 0o600)
			case unsafeDirectory:
				err = os.Mkdir(path, 0o700)
			case unsafeMode:
				err = os.WriteFile(path, []byte(`[]`), 0o644)
			case unsafeHardlink:
				err = os.WriteFile(path, []byte(`[]`), 0o600)
				if err == nil {
					err = os.Link(path, path+".link")
				}
			}

			if err != nil {
				t.Fatal(err)
			}

			if _, err := store.Names(t.Context()); err == nil {
				t.Fatal("accepted unsafe index")
			}
		})
	}
}

func TestSecretReadRevalidatesKeychainValue(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	for _, value := range [][]byte{[]byte("bad\nvalue"), bytes.Repeat([]byte("x"), 16385)} {
		if err := store.backend.native.Create(t.Context(), namespace, "token", value); err != nil {
			t.Fatal(err)
		}

		if _, err := store.Read(t.Context(), "token"); !errors.Is(err, errInvalidValue) {
			t.Fatalf("invalid backend value: %v", err)
		}

		if err := store.backend.native.Delete(t.Context(), namespace, "token"); err != nil {
			t.Fatal(err)
		}
	}
	// An unlisted item models the documented crash window. Retrying Set repairs the index.
	if err := store.backend.native.Create(t.Context(), namespace, "token", []byte("unlisted")); err != nil {
		t.Fatal(err)
	}

	if err := store.Set(t.Context(), "token", []byte("recovered")); err != nil {
		t.Fatal(err)
	}

	names, err := store.Names(t.Context())

	data, _ := json.Marshal(names)
	if err != nil || string(data) != `["token"]` {
		t.Fatal("index not repaired")
	}
}

//nolint:paralleltest // Umask affects the whole test process.
func TestSecretLockRestrictiveUmask(t *testing.T) {
	store := testStore(t)
	previous := unix.Umask(0o777)
	lock, err := store.lock()

	unix.Umask(previous)

	if err != nil {
		t.Fatalf("first lock under restrictive umask: %v", err)
	}

	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(store.directory.Name(), "secrets.lock"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("new lock mode: %v", err)
	}

	if err := store.Set(t.Context(), "token", []byte("normal-run")); err != nil {
		t.Fatalf("subsequent mutation: %v", err)
	}

	path := filepath.Join(store.directory.Name(), "secrets.lock")
	for _, mode := range []os.FileMode{0, 0o644} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}

		lock, err := store.lock()
		if err != nil {
			t.Fatalf("recover existing lock mode %o: %v", mode, err)
		}

		releaseLock(lock)

		info, err = os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal("existing lock permissions not repaired")
		}
	}
}

func TestSecretReplacementCreateFailure(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	if err := store.Set(t.Context(), "token", []byte("old-distinctive-secret-marker")); err != nil {
		t.Fatal(err)
	}
	// Bypass public value validation to make the real provider reject Create after the real Delete.
	err := store.mutate(t.Context(), "token", []byte{})
	if err == nil || err.Error() != "cannot create Keychain secret after deletion; previous value was not restored" {
		t.Fatalf("replacement did not return the sanitized create error: %v", err)
	}

	if value, err := store.Read(t.Context(), "token"); err == nil || len(value) != 0 {
		t.Fatal("failed replacement retained the old value")
	}

	if err := store.Set(t.Context(), "token", []byte("retry-value")); err != nil {
		t.Fatal(err)
	}

	value, err := store.Read(t.Context(), "token")
	if err != nil || string(value) != "retry-value" {
		t.Fatalf("replacement retry failed: %v", err)
	}
}

func TestSecretLockReleaseAcrossFork(t *testing.T) {
	t.Parallel()
	store := testStore(t)

	lock, err := store.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseLock(lock)

	child := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf ready; read -r ignored || :")
	child.ExtraFiles = []*os.File{lock}

	input, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	defer func() { input.Close(); child.Wait() }()

	ready := make([]byte, 5)
	if _, err := io.ReadFull(output, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("child did not inherit descriptor: %v", err)
	}

	releaseLock(lock)

	next, err := store.lock()
	if err != nil {
		t.Fatalf("released lock remained held by child: %v", err)
	}

	releaseLock(next)
}
