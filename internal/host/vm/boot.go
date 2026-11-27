// Package vm starts a Linux VM in a dedicated worker process.
package vm

import (
	"fmt"
	"os"
	"runtime"
	"syscall"

	"github.com/ebitengine/purego"
)

// Config describes the devices and boot assets of one physical-host VM worker.
type Config struct {
	Library     string
	Kernel      string
	Initrd      string
	CommandLine string
	Console     string
	CPUs        uint8
	MemoryMiB   uint32
	Network     bool
	Disks       []Disk
	Sockets     []Socket
	Shares      []Share
}

// Disk attaches one host-owned block image.
type Disk struct {
	ID       string
	Path     string
	ReadOnly bool
}

// Socket maps a guest vsock port to a host Unix socket.
type Socket struct {
	Port         uint32
	Path         string
	GuestListens bool
}

// Share attaches a directory with a guest-visible virtiofs tag.
type Share struct {
	Tag      string
	Path     string
	ReadOnly bool
}

// Boot enters libkrun. The worker exits when the guest shuts down.
func Boot(spec Config) error {
	handle, err := purego.Dlopen(spec.Library, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return fmt.Errorf("load libkrun: %w", err)
	}

	var (
		addNet                           func(uint32, *byte, int32, *byte, uint32, uint32) int32
		addShare                         func(uint32, string, string, uint64, bool) int32
		create                           func() int32
		config                           func(uint32, uint8, uint32) int32
		disableVSock, disableInit, enter func(uint32) int32
		setReporting                     func(uint32, uint32) int32
		addVSock                         func(uint32, uint32) int32
		addPort                          func(uint32, uint32, string, bool) int32
		addDisk                          func(uint32, string, string, bool) int32
		setKernel                        func(uint32, string, uint32, *byte, string) int32
		setConsole                       func(uint32, string) int32
	)

	for name, target := range map[string]any{
		"krun_add_net_unixgram":                     &addNet,
		"krun_add_virtiofs3":                        &addShare,
		"krun_set_balloon_free_page_reporting_mode": &setReporting,
		"krun_add_vsock":                            &addVSock, "krun_add_vsock_port2": &addPort,
		"krun_create_ctx": &create, "krun_set_vm_config": &config,
		"krun_disable_implicit_vsock": &disableVSock, "krun_disable_implicit_init": &disableInit,
		"krun_add_disk": &addDisk, "krun_set_kernel": &setKernel,
		"krun_set_console_output": &setConsole, "krun_start_enter": &enter,
	} {
		addr, lookupErr := purego.Dlsym(handle, name)
		if lookupErr != nil {
			return fmt.Errorf("resolve %s: %w", name, lookupErr)
		}

		purego.RegisterFunc(target, addr)
	}

	id := create()
	if err := result("create context", id); err != nil {
		return err
	}

	ctx := uint32(id) //nolint:gosec // Negative results returned above.
	if err := result("configure VM", config(ctx, spec.CPUs, spec.MemoryMiB)); err != nil {
		return err
	}

	if runtime.GOOS == "darwin" {
		if err := result("enable free page replacement", setReporting(ctx, 1)); err != nil {
			return err
		}
	}

	if err := result("disable implicit vsock", disableVSock(ctx)); err != nil {
		return err
	}

	if spec.Network {
		mac := [6]byte{2, 0, 0, 0, 0, 2}
		if err := result("attach isolated virtio network", addNet(ctx, nil, 3, &mac[0], 0, 0)); err != nil {
			return err
		}
	}

	if err := result("add vsock without socket impersonation", addVSock(ctx, 0)); err != nil {
		return err
	}

	for _, socket := range spec.Sockets {
		if err := result("attach vsock port", addPort(ctx, socket.Port, socket.Path, socket.GuestListens)); err != nil {
			return err
		}
	}

	if err := result("disable implicit init", disableInit(ctx)); err != nil {
		return err
	}

	for _, disk := range spec.Disks {
		if err := result("attach disk "+disk.ID, addDisk(ctx, disk.ID, disk.Path, disk.ReadOnly)); err != nil {
			return err
		}
	}

	for _, share := range spec.Shares {
		if err := result("attach share "+share.Tag, addShare(ctx, share.Tag, share.Path, 0, share.ReadOnly)); err != nil {
			return err
		}
	}

	if err := result("configure console", setConsole(ctx, spec.Console)); err != nil {
		return err
	}

	format := uint32(1) // ELF vmlinux on amd64.
	if runtime.GOARCH == "arm64" {
		format = 0 // Uncompressed Linux Image.
	}

	ramdisk, err := initrdPath(spec.Initrd)
	if err != nil {
		return err
	}

	if err := result("configure Ubuntu kernel", setKernel(ctx, spec.Kernel, format, ramdisk, spec.CommandLine)); err != nil {
		return err
	}

	return result("enter VM", enter(ctx))
}

func result(operation string, code int32) error {
	if code < 0 {
		return fmt.Errorf("%s: %w", operation, syscall.Errno(-int64(code)))
	}

	return nil
}

func initrdPath(path string) (*byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect initramfs: %w", err)
	}

	if info.Size() == 0 {
		return nil, nil //nolint:nilnil // libkrun requires NULL for a directly bootable disk.
	}

	ptr, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("encode initramfs path: %w", err)
	}

	return ptr, nil
}
