// Package vm owns the guest disk and runs libkrun in the owner process.
package vm

import (
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"strings"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// Options describes one boot with a native Linux kernel.
// Disk is optional. Socket must already have a host listener.
// Network is a caller-owned connected Unix stream. Nil disables the NIC.
type Options struct {
	SSHSocket                                                string
	Library, Kernel, Initramfs, Disk, Socket, Token, Console string
	CPU, MemoryMiB                                           int
	Network                                                  *os.File
	Diagnostics                                              *os.File
}

// Probe checks the installed ABI and context lifecycle without starting a VM.
func Probe(library string) error {
	handle, err := purego.Dlopen(library, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return fmt.Errorf("load libkrun: %w", err)
	}
	defer func() { _ = purego.Dlclose(handle) }()

	var api krun
	if err := api.bind(handle); err != nil {
		return err
	}

	id := api.create()
	if id < 0 {
		return result("krun_create_ctx", id)
	}

	return result("krun_free_ctx", api.free(uint32(id)))
}

// Boot must run in a dedicated process. On success libkrun exits the process
// at shutdown, so the OS releases the disk lock together with the VM.
func Boot(opts Options) error {
	if err := opts.validate(); err != nil {
		return err
	}

	if opts.Disk != "" {
		disk, err := lockDisk(opts.Disk)
		if err != nil {
			return err
		}

		defer func() { _ = disk.Close() }()
	}

	handle, err := purego.Dlopen(opts.Library, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return fmt.Errorf("load libkrun %q: %w", opts.Library, err)
	}

	defer func() { _ = purego.Dlclose(handle) }()

	var api krun
	if err := api.bind(handle); err != nil {
		return err
	}

	if opts.Diagnostics != nil {
		fd, err := duplicateFD(opts.Diagnostics)
		if err != nil {
			return err
		}

		// krun_init_log takes ownership of the fd. Errors only, no ANSI or environment overrides.
		if err := result("krun_init_log", api.initLog(int32(fd), 1, 2, 1)); err != nil { //nolint:gosec // fcntl returns a C int.
			return err
		}
	}

	id := api.create()
	if id < 0 {
		return result("krun_create_ctx", id)
	}

	ctx := uint32(id)
	defer api.free(ctx)

	if err := api.configure(ctx, opts); err != nil {
		return err
	}

	return api.enter(ctx, opts.Network)
}

func lockDisk(path string) (*os.File, error) {
	disk, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("open VM disk: %w", err)
	}

	if err := unix.Flock(int(disk.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = disk.Close()

		return nil, fmt.Errorf("lock VM disk %q: %w", path, err)
	}

	return disk, nil
}

// Platform pairs bundled file names with the kernel format in libkrun.h.
type Platform struct {
	Library, Kernel string
	format          uint32
}

// Native selects the components for the running host.
func Native() (Platform, error) {
	return platform(runtime.GOOS, runtime.GOARCH)
}

func platform(osName, arch string) (Platform, error) {
	const kernelRaw, kernelELF = 0, 1

	switch osName + "/" + arch {
	case "darwin/arm64":
		return Platform{"libkrun.dylib", "Image", kernelRaw}, nil
	case "linux/arm64":
		return Platform{"libkrun.so", "Image", kernelRaw}, nil
	case "linux/amd64":
		return Platform{"libkrun.so", "vmlinux", kernelELF}, nil
	default:
		return Platform{}, fmt.Errorf("unsupported VM host: %s/%s", osName, arch)
	}
}

func (o Options) validate() error {
	if _, err := Native(); err != nil {
		return err
	}

	if !regexp.MustCompile(`^[a-zA-Z0-9_=-]{1,256}$`).MatchString(o.Token) {
		return errors.New("invalid VM boot token")
	}

	for _, path := range []string{o.Library, o.Kernel, o.Initramfs, o.Socket, o.Console} {
		if path == "" || strings.ContainsRune(path, 0) {
			return errors.New("missing or invalid VM boot path")
		}
	}

	return nil
}

// Signatures match libkrun 1.19.8 include/libkrun.h.
type krun struct {
	initLog      func(int32, uint32, uint32, uint32) int32
	create       func() int32
	free         func(uint32) int32
	setVM        func(uint32, uint8, uint32) int32
	setKernel    func(uint32, string, uint32, string, string) int32
	addDisk      func(uint32, string, string, bool) int32
	addNetwork   func(uint32, *byte, int32, *[6]byte, uint32, uint32) int32
	disableVsock func(uint32) int32
	addVsock     func(uint32, uint32) int32
	addPort      func(uint32, uint32, string) int32
	setConsole   func(uint32, string) int32
	start        func(uint32) int32
}

func (k *krun) bind(handle uintptr) error {
	for name, fn := range map[string]any{
		"krun_init_log":               &k.initLog,
		"krun_create_ctx":             &k.create,
		"krun_free_ctx":               &k.free,
		"krun_set_vm_config":          &k.setVM,
		"krun_set_kernel":             &k.setKernel,
		"krun_add_disk":               &k.addDisk,
		"krun_add_net_unixstream":     &k.addNetwork,
		"krun_disable_implicit_vsock": &k.disableVsock,
		"krun_add_vsock":              &k.addVsock,
		"krun_add_vsock_port":         &k.addPort,
		"krun_set_console_output":     &k.setConsole,
		"krun_start_enter":            &k.start,
	} {
		addr, err := purego.Dlsym(handle, name)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", name, err)
		}

		purego.RegisterFunc(fn, addr)
	}

	return nil
}

func (k *krun) configure(ctx uint32, o Options) error {
	cpu, mem := o.CPU, o.MemoryMiB
	if cpu < 1 || cpu > math.MaxUint8 || mem < 1 || mem > math.MaxUint32 {
		return errors.New("CPU or memory outside libkrun range")
	}

	if err := result("krun_set_vm_config", k.setVM(ctx, uint8(cpu), uint32(mem))); err != nil {
		return err
	}

	host, err := Native()
	if err != nil {
		return err
	}

	cmdline := "console=hvc0 quiet panic=1 rdinit=/init sbxr.token=" + o.Token
	if runtime.GOARCH == "amd64" {
		cmdline += " reboot=k"
	}

	if err := result("krun_set_kernel", k.setKernel(ctx, o.Kernel, host.format, o.Initramfs, cmdline)); err != nil {
		return err
	}

	if o.Disk != "" {
		if err := result("krun_add_disk", k.addDisk(ctx, "root", o.Disk, false)); err != nil {
			return err
		}
	}

	// The implicit device enables host TCP/UDP forwarding when no NIC exists.
	if err := result("krun_disable_implicit_vsock", k.disableVsock(ctx)); err != nil {
		return err
	}

	if err := result("krun_add_vsock", k.addVsock(ctx, 0)); err != nil {
		return err
	}

	if err := result("krun_add_vsock_port", k.addPort(ctx, 1024, o.Socket)); err != nil {
		return err
	}

	if o.SSHSocket != "" {
		if err := result("krun_add_vsock_port", k.addPort(ctx, 1025, o.SSHSocket)); err != nil {
			return err
		}
	}

	return result("krun_set_console_output", k.setConsole(ctx, o.Console))
}

func (k *krun) enter(ctx uint32, network *os.File) error {
	if network != nil {
		fd, err := duplicateFD(network)
		if err != nil {
			return err
		}

		// libkrun stores a raw fd until the guest activates the NIC. Only
		// pre-boot failures return to Go, before the worker takes ownership.
		defer func() { _ = unix.Close(fd) }()

		mac := [6]byte{0x02, 0, 0, 0, 0, 0x02}
		socket := int32(fd) //nolint:gosec // F_DUPFD_CLOEXEC returns a C int.

		if err := result("krun_add_net_unixstream", k.addNetwork(ctx, nil, socket, &mac, 0, 0)); err != nil {
			return err
		}
	}

	return result("krun_start_enter", k.start(ctx))
}

func duplicateFD(file *os.File) (int, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return -1, fmt.Errorf("access file descriptor: %w", err)
	}

	var fd int

	if controlErr := raw.Control(func(src uintptr) {
		fd, err = unix.FcntlInt(src, unix.F_DUPFD_CLOEXEC, 3)
	}); controlErr != nil {
		return -1, fmt.Errorf("access file descriptor: %w", controlErr)
	}

	if err != nil {
		return -1, fmt.Errorf("duplicate file descriptor: %w", err)
	}

	return fd, nil
}

func result(name string, code int32) error {
	if code < 0 {
		return fmt.Errorf("%s: %w", name, unix.Errno(-code))
	}

	return nil
}
