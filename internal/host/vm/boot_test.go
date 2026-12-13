package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func TestPlatform(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		osName, arch string
		want         Platform
	}{
		{"darwin", "arm64", Platform{"libkrun.dylib", "Image", 0}},
		{"linux", "arm64", Platform{"libkrun.so", "Image", 0}},
		{"linux", "amd64", Platform{"libkrun.so", "vmlinux", 1}},
	} {
		got, err := platform(tt.osName, tt.arch)
		if err != nil || got != tt.want {
			t.Errorf("%s/%s: got %+v, %v, want %+v", tt.osName, tt.arch, got, err, tt.want)
		}
	}

	if _, err := platform("darwin", "amd64"); err == nil {
		t.Error("accepted unsupported Intel Mac")
	}
}

func TestDiskExcludesSecondOwner(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	first, err := lockDisk(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := lockDisk(path); !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("second owner: want lock contention, got %v", err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	next, err := lockDisk(path)
	if err != nil {
		t.Fatal(err)
	}

	next.Close()
}

func TestResourceLimits(t *testing.T) {
	t.Parallel()

	for _, opts := range []Options{
		{CPU: 0, MemoryMiB: 512},
		{CPU: 256, MemoryMiB: 512},
		{CPU: 1, MemoryMiB: 0},
		{CPU: 1, MemoryMiB: 1 << 32},
	} {
		if err := new(krun).configure(0, opts); err == nil {
			t.Errorf("accepted CPU=%d memory=%d", opts.CPU, opts.MemoryMiB)
		}
	}
}

func TestBootRejectsCommandLineInjection(t *testing.T) {
	t.Parallel()

	opts := Options{Token: "secret init=/bin/sh"}
	if err := Boot(opts); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected redacted error, got %v", err)
	}
}

func TestNetworkOwnershipOnBootFailure(t *testing.T) {
	t.Parallel()

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	network := os.NewFile(uintptr(pair[0]), "guest")
	defer network.Close()
	defer unix.Close(pair[1])

	api := krun{
		addNetwork: func(ctx uint32, path *byte, fd int32, mac *[6]byte, features, flags uint32) int32 {
			if ctx != 42 || path != nil || int(fd) == pair[0] || *mac != [6]byte{2, 0, 0, 0, 0, 2} || features != 0 || flags != 0 {
				t.Fatal("invalid virtio-net configuration")
			}

			if _, err := unix.Write(int(fd), []byte("a")); err != nil {
				t.Fatal(err)
			}

			return 0
		},
		start: func(uint32) int32 { return -int32(unix.EINVAL) },
	}

	if err := api.enter(42, network); !errors.Is(err, unix.EINVAL) {
		t.Fatalf("want start failure, got %v", err)
	}

	if _, err := network.WriteString("b"); err != nil {
		t.Fatal(err)
	}

	network.Close()

	var data [2]byte
	if _, err := unix.Read(pair[1], data[:]); err != nil || string(data[:]) != "ab" {
		t.Fatalf("socket data %q: %v", data, err)
	}

	if n, _, err := unix.Recvfrom(pair[1], data[:], unix.MSG_DONTWAIT); n != 0 || err != nil {
		t.Fatalf("expected EOF after closing caller socket, got %d bytes: %v", n, err)
	}
}

func TestLibkrunConfiguration(t *testing.T) {
	t.Parallel()

	library := os.Getenv("SBXR_TEST_LIBKRUN")
	if library == "" {
		t.Skip("set SBXR_TEST_LIBKRUN to test the native library")
	}

	handle, err := purego.Dlopen(library, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		t.Fatal(err)
	}

	defer purego.Dlclose(handle)

	var api krun
	if err := api.bind(handle); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	opts := Options{
		CPU: 2, MemoryMiB: 512, Token: "test",
		Kernel: filepath.Join(dir, "Image"), Initramfs: filepath.Join(dir, "initramfs"),
		Socket: filepath.Join(dir, "sock"), Console: filepath.Join(dir, "console"),
	}

	disk := filepath.Join(dir, "disk")
	for _, path := range []string{opts.Kernel, opts.Initramfs, disk} {
		if err := os.WriteFile(path, make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, opts.Disk = range []string{"", disk} {
		id := api.create()
		if id < 0 {
			t.Fatal(result("krun_create_ctx", id))
		}

		ctx := uint32(id)
		err := api.configure(ctx, opts)

		if freeErr := result("krun_free_ctx", api.free(ctx)); freeErr != nil {
			t.Error(freeErr)
		}

		if err != nil {
			t.Fatal(err)
		}
	}
}
