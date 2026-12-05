//go:build vm

package vmm

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

//nolint:paralleltest // One VM test owns the host virtualization resources.
func TestRealVMBootAndPersistentData(
	t *testing.T,
) {
	vmBinary := requiredEnvironment(t, "SBXR_VM_BINARY")
	imageDir := requiredEnvironment(t, "SBXR_IMAGE_DIR")
	libDir := requiredEnvironment(t, "SBXR_LIB_DIR")

	workDir := shortVMTempDir(t)
	dataPath := filepath.Join(workDir, "data.ext4")

	dataFile, err := os.OpenFile(dataPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err := dataFile.Truncate(8 << 30); err != nil {
		_ = dataFile.Close()

		t.Fatal(err)
	}

	if err := dataFile.Close(); err != nil {
		t.Fatal(err)
	}

	first := bootVM(
		t,
		vmBinary,
		imageDir,
		libDir,
		dataPath,
		workDir,
		"first",
		"sbxr.data_init=blank",
		"SBXR_SYSTEMD_READY",
	)
	assertConsole(t, first.console, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_WRITTEN")
	assertGuestInfo(t, first.info)

	if strings.Contains(first.console, "SBXR_ROOT_RW") {
		t.Fatal("first boot wrote to the read-only root")
	}

	second := bootVM(t, vmBinary, imageDir, libDir, dataPath, workDir, "second", "", "SBXR_SYSTEMD_READY")
	assertConsole(t, second.console, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_DATA_PERSISTED")
	assertGuestInfo(t, second.info)

	if first.info.BootID == second.info.BootID {
		t.Fatalf("both boots reported the same boot ID %q", first.info.BootID)
	}
}

type bootResult struct {
	console string
	info    guestapi.InfoResponse
}

type inspectionResult struct {
	info guestapi.InfoResponse
	err  error
}

func bootVM(
	t *testing.T,
	vmBinary, imageDir, libDir, dataPath, workDir, name, cmdline, readyMarker string,
) bootResult {
	t.Helper()

	runDir := filepath.Join(workDir, name)
	if err := os.Mkdir(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	consolePath := filepath.Join(runDir, "console.log")
	agentSocket := filepath.Join(runDir, guestapi.AgentSocketName)
	cfg := Config{
		LibDir:       libDir,
		Kernel:       filepath.Join(imageDir, "kernel"),
		KernelFormat: imageKernelFormat(),
		Initramfs:    filepath.Join(imageDir, "initramfs.cpio"),
		Cmdline:      cmdline,
		CPUs:         2,
		MemoryMiB:    2048,
		Disks: []Disk{
			{ID: RootBlockID, Path: filepath.Join(imageDir, "root.ext4"), ReadOnly: true},
			{ID: DataBlockID, Path: dataPath, ReadOnly: false},
		},
		NetFD: -1,
		VsockPorts: []VsockPort{
			{Port: guestapi.AgentPort, Path: agentSocket, Listen: true},
		},
		ConsolePath: consolePath,
	}

	configData, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(runDir, "config.json")
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, vmBinary, "__vm", configPath)
	inspected := make(chan inspectionResult, 1)

	go func() {
		info, err := inspectVM(ctx, consolePath, agentSocket, readyMarker)
		if err != nil {
			cancel()
		}

		inspected <- inspectionResult{info: info, err: err}
	}()

	output, runErr := command.CombinedOutput()

	cancel()

	inspection := <-inspected

	console, readErr := os.ReadFile(consolePath)
	if readErr != nil {
		t.Fatalf("%s boot: read console: %v; sbxr output: %s", name, readErr, output)
	}

	if inspection.err != nil {
		t.Fatalf(
			"%s boot: inspect guest: %v; sbxr error: %v; output: %s; console:\n%s",
			name,
			inspection.err,
			runErr,
			output,
			console,
		)
	}

	if runErr != nil {
		t.Fatalf("%s boot: sbxr __vm: %v; output: %s; console:\n%s", name, runErr, output, console)
	}

	return bootResult{
		console: string(console),
		info:    inspection.info,
	}
}

func inspectVM(
	ctx context.Context,
	consolePath, agentSocket, readyMarker string,
) (guestapi.InfoResponse, error) {
	client := guestclient.New(agentSocket)

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var lastPingErr error

	for {
		console, err := os.ReadFile(consolePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return guestapi.InfoResponse{}, fmt.Errorf("read console while waiting for guest: %w", err)
		}

		if strings.Contains(string(console), readyMarker) {
			lastPingErr = client.Ping(ctx)
			if lastPingErr == nil {
				break
			}
		}

		select {
		case <-ctx.Done():
			if lastPingErr != nil {
				return guestapi.InfoResponse{}, fmt.Errorf(
					"wait for %s and guest agent: %w",
					readyMarker,
					errors.Join(ctx.Err(), fmt.Errorf("last ping: %w", lastPingErr)),
				)
			}

			return guestapi.InfoResponse{}, fmt.Errorf("wait for %s and guest agent: %w", readyMarker, ctx.Err())
		case <-ticker.C:
		}
	}

	var (
		info        guestapi.InfoResponse
		lastInfoErr error
	)

	for {
		info, lastInfoErr = client.Info(ctx)
		if lastInfoErr == nil && info.SystemdState != "initializing" && info.SystemdState != "starting" {
			break
		}

		select {
		case <-ctx.Done():
			if lastInfoErr != nil {
				return guestapi.InfoResponse{}, fmt.Errorf(
					"wait for guest Info and settled systemd state: %w",
					errors.Join(ctx.Err(), fmt.Errorf("last Info call: %w", lastInfoErr)),
				)
			}

			return guestapi.InfoResponse{}, fmt.Errorf("wait for settled systemd state: %w", ctx.Err())
		case <-ticker.C:
		}
	}

	if err := client.Shutdown(ctx); err != nil {
		return guestapi.InfoResponse{}, fmt.Errorf("shut down guest: %w", err)
	}

	return info, nil
}

func imageKernelFormat() int {
	if runtime.GOARCH == "arm64" {
		return kernelFormatRaw
	}

	return kernelFormatELF
}

func requiredEnvironment(t *testing.T, name string) string {
	t.Helper()

	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required by the real-VM test", name)
	}

	path, err := filepath.Abs(value)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func shortVMTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "sbxr-vm-") //nolint:usetesting // t.TempDir can exceed the macOS unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove VM test directory: %v", err)
		}
	})

	return dir
}

func assertGuestInfo(t *testing.T, info guestapi.InfoResponse) {
	t.Helper()

	if info.BootID == "" {
		t.Fatal("guest Info returned an empty boot ID")
	}

	switch info.SystemdState {
	case "running":
		if len(info.SystemdFailures) != 0 {
			t.Fatalf("running systemd reported failed units: %v", info.SystemdFailures)
		}
	case "degraded":
		if len(info.SystemdFailures) == 0 {
			t.Fatal("degraded systemd did not list a failed unit")
		}

		t.Logf("guest systemd is degraded: %s", strings.Join(info.SystemdFailures, "; "))
	default:
		t.Fatalf(
			"guest systemd state = %q, want running or degraded; failed units: %v",
			info.SystemdState,
			info.SystemdFailures,
		)
	}
}

func assertConsole(t *testing.T, console string, markers ...string) {
	t.Helper()

	for _, marker := range markers {
		if !strings.Contains(console, marker) {
			t.Errorf("console does not contain %q:\n%s", marker, console)
		}
	}
}
