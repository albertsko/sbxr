// Package vm starts a host VM in a dedicated worker process.
package vm

import (
	"fmt"
	"os"
	"runtime"
	"syscall"

	"github.com/albertsko/sbxr/internal/protocol"

	"github.com/ebitengine/purego"
)

// Boot opens a raw disk and starts Ubuntu. libkrun exits the worker on guest shutdown.
func Boot(library, kernel, initrd, disk, data, console, socket, egress, ports string, cpus uint8, memory uint32, shares []protocol.Share) error {
	handle, err := purego.Dlopen(library, purego.RTLD_NOW|purego.RTLD_LOCAL)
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
	if err := result("configure VM", config(ctx, cpus, memory)); err != nil {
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

	mac := [6]byte{2, 0, 0, 0, 0, 2}
	if err := result("attach isolated virtio network", addNet(ctx, nil, 3, &mac[0], 0, 0)); err != nil {
		return err
	}

	if err := result("add vsock without socket impersonation", addVSock(ctx, 0)); err != nil {
		return err
	}

	if err := result("expose guest Docker socket", addPort(ctx, 2375, socket, true)); err != nil {
		return err
	}

	if err := result("forward published ports", addPort(ctx, 2377, ports, true)); err != nil {
		return err
	}

	if err := result("connect guest egress to host proxy", addPort(ctx, 3128, egress, false)); err != nil {
		return err
	}

	if err := result("disable implicit init", disableInit(ctx)); err != nil {
		return err
	}

	if err := result("attach raw root disk", addDisk(ctx, "root", disk, false)); err != nil {
		return err
	}

	if err := result("attach Docker data disk", addDisk(ctx, "data", data, false)); err != nil {
		return err
	}

	for i, share := range shares {
		if err := result("add project share", addShare(ctx, fmt.Sprintf("sbxr%d", i), share.Path, 0, share.ReadOnly)); err != nil {
			return err
		}
	}

	if err := result("configure console", setConsole(ctx, console)); err != nil {
		return err
	}

	format := uint32(1) // ELF vmlinux on amd64.
	if runtime.GOARCH == "arm64" {
		format = 0 // Uncompressed Linux Image.
	}

	info, err := os.Stat(initrd)
	if err != nil {
		return fmt.Errorf("inspect initramfs: %w", err)
	}

	var ramdisk *byte
	if info.Size() > 0 {
		ramdisk, err = syscall.BytePtrFromString(initrd)
		if err != nil {
			return fmt.Errorf("encode initramfs path: %w", err)
		}
	}

	if err := result("configure Ubuntu kernel", setKernel(ctx, kernel, format, ramdisk, "console=hvc0 root=/dev/vda rootfstype=ext4 rootwait rw page_reporting.page_reporting_order=4")); err != nil {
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
