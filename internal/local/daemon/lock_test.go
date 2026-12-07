package daemon

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
)

func TestDaemonOwnership(t *testing.T) {
	t.Parallel()
	root := shortDirectory(t)

	lock, err := lockDaemon(root)
	if err != nil {
		t.Fatalf("first owner: %v", err)
	}
	defer lock.Close()

	socket := filepath.Join(root, "daemon.sock")

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: testUnix})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	second, err := lockDaemon(root)
	if second != nil {
		second.Close()
	}

	if !errors.Is(err, vmstore.ErrBusy) {
		t.Fatalf("contender error = %v, want busy", err)
	}

	connection, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatalf("owner socket disturbed: %v", err)
	}

	connection.Close()

	before, err := os.Stat(filepath.Join(root, "daemon.lock"))
	if err != nil {
		t.Fatal(err)
	}

	lock.Close()

	replacement, err := lockDaemon(root)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()

	after, err := os.Stat(filepath.Join(root, "daemon.lock"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("lock inode replaced: %v", err)
	}
}

func TestDaemonLockRejectsUnsafeFiles(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{testSymlink, "fifo", "directory", "public", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := shortDirectory(t)
			path := filepath.Join(root, "daemon.lock")

			switch kind {
			case testSymlink:
				if err := os.Symlink(filepath.Join(root, "absent"), path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := syscall.Mkfifo(path, 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatal(err)
				}

				if kind == "hardlink" {
					if err := os.Chmod(path, 0o600); err != nil {
						t.Fatal(err)
					}

					if err := os.Link(path, filepath.Join(root, "alias")); err != nil {
						t.Fatal(err)
					}
				}
			}

			lock, err := lockDaemon(root)
			if lock != nil {
				lock.Close()
			}

			if err == nil {
				t.Fatal("unsafe lock accepted")
			}
		})
	}
}

func TestDaemonSocketRecovery(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{testStale, "live", "regular", testSymlink} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := shortDirectory(t)
			socket := filepath.Join(root, "daemon.sock")

			switch kind {
			case "regular":
				if err := os.WriteFile(socket, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case testSymlink:
				if err := os.Symlink(filepath.Join(root, "missing"), socket); err != nil {
					t.Fatal(err)
				}
			default:
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: testUnix})
				if err != nil {
					t.Fatal(err)
				}

				listener.SetUnlinkOnClose(false)
				defer listener.Close()

				if kind == testStale {
					listener.Close()
				}
			}

			listener, err := listenDaemon(t.Context(), root)
			if kind == testStale {
				if err != nil {
					t.Fatal(err)
				}

				listener.Close()
			} else {
				if listener != nil {
					listener.Close()
				}

				if err == nil {
					t.Fatal("unsafe socket replaced")
				}

				if _, err := os.Lstat(socket); err != nil {
					t.Fatalf("existing path removed: %v", err)
				}
			}
		})
	}
}

const (
	testSymlink = "symlink"
	testUnix    = "unix"
)
