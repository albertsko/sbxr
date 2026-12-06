//go:build darwin || linux

package vmm

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	freePageReportingDefault = 0
	freePageReportingReplace = 1
)

// Run loads libkrun, configures cfg, and enters the VM.
func Run(cfg Config) (retErr error) {
	if err := cfg.Validate(); err != nil {
		return err
	}

	cmdline, err := BuildCmdline(cfg.Cmdline)
	if err != nil {
		return err
	}

	lib, err := load(cfg.LibDir)
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, lib.close())
	}()

	return run(cfg, cmdline, &lib.symbols)
}

func run(cfg Config, cmdline string, api *symbols) (retErr error) {
	format, ok := kernelFormatForArchitecture(runtime.GOARCH)
	if !ok {
		return fmt.Errorf("unsupported kernel architecture %q", runtime.GOARCH)
	}

	ctxResult := api.CreateCtx()
	if ctxResult < 0 {
		return krunError("krun_create_ctx", ctxResult)
	}

	ctxID := uint32(ctxResult)

	ctxActive := true
	defer func() {
		if !ctxActive {
			return
		}

		retErr = errors.Join(retErr, krunResult("krun_free_ctx", api.FreeCtx(ctxID)))
	}()

	if err := krunResult("krun_set_vm_config", api.SetVMConfig(ctxID, cfg.CPUs, cfg.MemoryMiB)); err != nil {
		return err
	}

	initramfs := append([]byte(cfg.Initramfs), 0)
	if err := krunResult(
		"krun_set_kernel",
		//nolint:gosec // kernelFormatForArchitecture restricts the format to 0 or 1.
		api.SetKernel(
			ctxID,
			cfg.Kernel,
			uint32(format),
			unsafe.Pointer(unsafe.SliceData(initramfs)),
			cmdline,
		),
	); err != nil {
		return err
	}

	runtime.KeepAlive(initramfs)

	for _, disk := range cfg.Disks {
		if err := krunResult("krun_add_disk", api.AddDisk(ctxID, disk.ID, disk.Path, disk.ReadOnly)); err != nil {
			return err
		}
	}

	if cfg.NetFD != -1 {
		mac, err := net.ParseMAC(cfg.MAC)
		if err != nil {
			return fmt.Errorf("parse MAC: %w", err)
		}

		if err := krunResult(
			"krun_add_net_unixgram",
			//nolint:gosec // Validate checks the C int range.
			api.AddNetUnixgram(
				ctxID,
				nil,
				int32(cfg.NetFD),
				unsafe.SliceData(mac),
				0,
				0,
			),
		); err != nil {
			return err
		}

		runtime.KeepAlive(mac)
	}

	if err := krunResult("krun_disable_implicit_vsock", api.DisableImplicitVsock(ctxID)); err != nil {
		return err
	}

	if len(cfg.VsockPorts) > 0 {
		if err := krunResult("krun_add_vsock", api.AddVsock(ctxID, 0)); err != nil {
			return err
		}
	}

	for _, port := range cfg.VsockPorts {
		if err := krunResult(
			"krun_add_vsock_port2",
			api.AddVsockPort(ctxID, port.Port, port.Path, port.Listen),
		); err != nil {
			return err
		}
	}

	if err := krunResult("krun_set_console_output", api.SetConsoleOutput(ctxID, cfg.ConsolePath)); err != nil {
		return err
	}

	if err := krunResult(
		"krun_set_balloon_free_page_reporting_mode",
		api.SetBalloonFreePageReportingMode(ctxID, freePageReportingMode(runtime.GOOS)),
	); err != nil {
		return err
	}

	shutdownFD := int32(-1)
	if runtime.GOOS == osDarwin {
		shutdownFD = api.GetShutdownEventFD(ctxID)
		if shutdownFD < 0 {
			return krunError("krun_get_shutdown_eventfd", shutdownFD)
		}
		defer func() {
			retErr = errors.Join(retErr, syscall.Close(int(shutdownFD)))
		}()
	}

	ctxActive = false

	return krunResult("krun_start_enter", api.StartEnter(ctxID))
}

func freePageReportingMode(goos string) uint32 {
	if goos == osDarwin {
		return freePageReportingReplace
	}

	return freePageReportingDefault
}

func krunResult(name string, result int32) error {
	if result == 0 {
		return nil
	}

	return krunError(name, result)
}

func krunError(name string, result int32) error {
	return fmt.Errorf("%s failed with libkrun error %d", name, result)
}
