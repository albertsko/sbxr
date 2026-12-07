package boot

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMountTarget(t *testing.T) {
	t.Parallel()

	for _, target := range []string{"/run", "other", ""} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "other", "docker"), 0o755); err != nil {
				t.Fatal(err)
			}

			if target == "" {
				if err := os.MkdirAll(filepath.Join(dir, "lib", "docker"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(target, filepath.Join(dir, "lib")); err != nil {
				t.Fatal(err)
			}

			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			f, err := mountTarget(root, "lib/docker")
			if target != "" {
				if err == nil {
					f.Close()
					t.Fatal("accepted persistent symlink")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			f.Close()
		})
	}
}

func TestLayout(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"", "1\n", "2\n", "1\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n2\n"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if version != "" {
				if err := os.WriteFile(filepath.Join(dir, "layout"), []byte(version), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			err = prepareLayout(root)
			if version != "" && version != "1\n" {
				if err == nil {
					t.Fatal("accepted unknown layout")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			got, err := os.ReadFile(filepath.Join(dir, "layout"))
			if err != nil || string(got) != "1\n" {
				t.Fatalf("layout = %q, %v", got, err)
			}

			for _, name := range []string{"etc/upper", "etc/work", "var/upper", "var/work", "docker", "containerd"} {
				f, err := mountTarget(root, name)
				if err != nil {
					t.Fatal(err)
				}

				f.Close()
			}
		})
	}
}

func TestLayoutRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"layout", "etc", "etc/upper", "docker"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(t.TempDir(), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}

			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			if err := prepareLayout(root); err == nil {
				t.Fatal("accepted symlink")
			}
		})
	}
}

func TestRegularTarget(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("file", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for _, name := range []string{"file", ".", "link", "missing"} {
		f, err := regularTarget(root, name)
		if name != "file" {
			if err == nil {
				f.Close()
				t.Fatalf("accepted %s", name)
			}

			continue
		}

		if err != nil {
			t.Fatal(err)
		}

		f.Close()
	}

	if f, err := mountTarget(root, "file"); err == nil {
		f.Close()
		t.Fatal("accepted regular file as directory")
	}
}

func TestBootParameters(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"", "sbxr.data_init=wrong", "sbxr.data_init=blanket", "xsbxr.data_init=blank",
		"sbxr.data_init=blank",
	} {
		root, data, permit := bootParameters(line)
		if root != "sbxr-root" || data != "sbxr-data" || permit != (line == "sbxr.data_init=blank") {
			t.Fatalf("%q: %q %q %t", line, root, data, permit)
		}
	}

	root, data, _ := bootParameters("sbxr.root=custom-root sbxr.data=custom-data")
	if root != "custom-root" || data != "custom-data" {
		t.Fatalf("serials: %q %q", root, data)
	}
}

func TestLayoutRejectsNonRegularVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(dir, "layout"), 0o600); err != nil {
		t.Fatal(err)
	}

	watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(watch)

	if _, err := unix.InotifyAddWatch(watch, filepath.Join(dir, "layout"), unix.IN_OPEN); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	if err := prepareLayout(root); err == nil {
		t.Fatal("accepted FIFO layout")
	}

	var events [4096]byte
	if _, err := unix.Read(watch, events[:]); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("layout rejection opened FIFO for I/O: %v", err)
	}
}

func TestMountTargetPinsDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "store"), 0o755); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	target, err := mountTarget(root, "store")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	if err := os.Rename(filepath.Join(dir, "store"), filepath.Join(dir, "original")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("/run", filepath.Join(dir, "store")); err != nil {
		t.Fatal(err)
	}

	pinned, err := os.Stat(fdPath(target))
	if err != nil {
		t.Fatal(err)
	}

	original, err := os.Stat(filepath.Join(dir, "original"))
	if err != nil {
		t.Fatal(err)
	}

	if !os.SameFile(pinned, original) {
		t.Fatal("target followed replacement symlink")
	}
}

func TestInitRejectsNonPID1(t *testing.T) {
	t.Parallel()

	if err := Init(nil); err == nil {
		t.Fatal("accepted non-PID 1 init")
	}
}

func TestFilesystemToolStatus(t *testing.T) {
	t.Parallel()

	for _, action := range []string{"check", formatAction} {
		if err := filesystemToolStatus(action, nil); err != nil {
			t.Fatal(err)
		}

		cmd := exec.CommandContext(t.Context(), "/usr/bin/false")

		err := filesystemToolStatus(action, cmd.Run())
		if (err == nil) != (action == "check") {
			t.Fatalf("%s exit 1: %v", action, err)
		}

		cmd = exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "missing"))
		if err := filesystemToolStatus(action, cmd.Run()); err == nil {
			t.Fatalf("%s accepted start failure", action)
		}

		cmd = exec.CommandContext(t.Context(), "/usr/bin/sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}

		if err := filesystemToolStatus(action, cmd.Wait()); err == nil {
			t.Fatalf("%s accepted signal", action)
		}
	}
}
