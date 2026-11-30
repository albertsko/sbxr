//go:build vm

package daemon_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	g4BootTimeout    = 8 * time.Minute
	g4RestartTimeout = 2 * time.Minute
	g4StopTimeout    = 2 * time.Minute
)

// TestInstalledUnitRecovery is G4: the native user unit restarts and adopts a real host VM.
func TestInstalledUnitRecovery(t *testing.T) { //nolint:paralleltest // The installed user unit and VM are process-global resources.
	if socket := os.Getenv("SBXR_TEST_RESIZE_PEER_SOCKET"); socket != "" {
		requireResizeRejected(t, socket, os.Getenv("SBXR_TEST_RESIZE_CAPABILITY"))
		return
	}

	requireUserManager(t)

	root := shortG4Dir(t)
	binary := installG4Layout(t, root)
	unitExecutable := g4UnitExecutable(t, root, binary)
	hostIP := g4HostAddress(t)
	echo := startG4EchoServer(t, hostIP)

	home := filepath.Join(root, "home")
	configHome := filepath.Join(root, "config")
	stateHome := filepath.Join(root, "state")
	cacheHome := filepath.Join(root, "cache")

	runtimeHome := filepath.Join(root, "runtime")
	for _, dir := range []string{home, configHome, stateHome, cacheHome, runtimeHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	label := fmt.Sprintf("dev.sbxr.g4.%d.%d", os.Getpid(), time.Now().UnixNano())
	unitHome := home
	unitConfigHome := filepath.Join(root, "unit-config")

	if runtime.GOOS == "linux" {
		unitHome, _ = os.UserHomeDir()
		unitConfigHome = filepath.Join(unitHome, ".config")
	}

	manager, err := unit.New(unit.Options{
		Executable: unitExecutable,
		Home:       unitHome,
		ConfigHome: unitConfigHome,
		StateHome:  filepath.Join(root, "unit-state"),
		Label:      label,
		Environment: map[string]string{
			"HOME":            home,
			"XDG_CONFIG_HOME": configHome,
			"XDG_STATE_HOME":  stateHome,
			"XDG_CACHE_HOME":  cacheHome,
			"XDG_RUNTIME_DIR": runtimeHome,
		},
		Logger: slog.New(slog.NewTextHandler(t.Output(), nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	identities := make([]state.ProcessIdentity, 0, 2)

	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_ = manager.Uninstall(cleanupCtx)

		for _, identity := range identities {
			if state.VerifyProcess(identity) == nil {
				if process, err := os.FindProcess(identity.PID); err == nil {
					_ = process.Signal(syscall.SIGKILL)
				}
			}
		}
	})

	installCtx, cancelInstall := context.WithTimeout(t.Context(), time.Minute)
	if err := manager.Install(installCtx); err != nil {
		cancelInstall()
		t.Fatal(err)
	}

	cancelInstall()

	socketPath := g4DaemonSocket(home, runtimeHome)
	waitG4RPC(t, socketPath, g4RestartTimeout)

	var created api.HostCreateResult
	g4Call(t, socketPath, 1, api.MethodHostCreate, api.HostCreateRequest{Name: "g4"}, &created)

	hostConfigPath := filepath.Join(configHome, "sbxr", "hosts", "g4.yaml")

	before, err := os.ReadFile(hostConfigPath)
	if err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256(before)

	prefix := netip.PrefixFrom(hostIP, hostIP.BitLen())
	content := "version: 1\negress:\n  allow:\n    - " + prefix.String() + "\n"

	var written api.ConfigWriteResult
	g4Call(t, socketPath, 2, api.MethodConfigWrite, api.ConfigWriteRequest{
		File:           "hosts/g4.yaml",
		Content:        content,
		ExpectedSHA256: hex.EncodeToString(digest[:]),
	}, &written)

	testG14ShellResize(t, socketPath)

	var started api.HostStartResult
	g4Call(t, socketPath, 3, api.MethodHostStart, api.HostStartRequest{Name: "g4"}, &started)

	repository := state.NewVMs(filepath.Join(stateHome, "sbxr"))

	persisted, err := repository.Load(t.Context(), "g4")
	if err != nil {
		t.Fatal(err)
	}

	identities = append(identities, persisted.Processes...)
	if len(identities) != 2 {
		t.Fatalf("host VM process count = %d, want 2", len(identities))
	}

	agentSocket := filepath.Join(g4RuntimeRoot(home, runtimeHome), "vms", "g4", guestapi.AgentSocketName)
	beforeInfo := waitG4Guest(t, agentSocket)
	runG4Probe(t, agentSocket, echo.address())

	var daemonStatus api.DaemonStatusResult
	g4Call(t, socketPath, 4, api.MethodDaemonStatus, api.DaemonStatusRequest{}, &daemonStatus)
	oldDaemonPID := daemonStatus.PID

	daemonProcess, err := os.FindProcess(oldDaemonPID)
	if err != nil {
		t.Fatal(err)
	}

	if err := daemonProcess.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill daemon PID %d: %v", oldDaemonPID, err)
	}

	newDaemonPID := waitG4DaemonRestart(t, manager, socketPath, oldDaemonPID)
	t.Logf("unit restarted daemon PID %d as PID %d", oldDaemonPID, newDaemonPID)

	waitG4HostRunning(t, socketPath)

	afterInfo := waitG4Guest(t, agentSocket)
	if afterInfo.BootID != beforeInfo.BootID {
		t.Fatalf("guest boot ID changed across daemon restart: %q then %q", beforeInfo.BootID, afterInfo.BootID)
	}

	runG4Probe(t, agentSocket, echo.address())

	stopCtx, cancelStop := context.WithTimeout(t.Context(), g4StopTimeout)
	if err := manager.Stop(stopCtx); err != nil {
		cancelStop()
		t.Fatal(err)
	}

	cancelStop()

	requireG4DaemonGone(t, newDaemonPID)

	for _, identity := range identities {
		waitG4ProcessGone(t, identity)
	}

	if _, err := os.Stat(socketPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon socket remains after unit stop: %v", err)
	}
}

func requireUserManager(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "linux" {
		return
	}

	output, err := exec.CommandContext(t.Context(), "systemctl", "--user", "is-system-running").CombinedOutput()
	if err != nil && strings.TrimSpace(string(output)) != "degraded" {
		t.Fatalf("systemd user manager is unavailable: %v: %s", err, output)
	}

	linger, err := exec.CommandContext(
		t.Context(),
		"loginctl",
		"show-user",
		strconv.Itoa(os.Getuid()),
		"--property=Linger",
		"--value",
	).CombinedOutput()
	if err != nil {
		t.Fatalf("check loginctl linger: %v: %s", err, linger)
	}

	t.Logf("systemd user linger: %s", strings.TrimSpace(string(linger)))
}

func installG4Layout(t *testing.T, root string) string {
	t.Helper()

	sourceBinary := requiredG4Path(t, "SBXR_VM_BINARY")
	imageDir := requiredG4Path(t, "SBXR_IMAGE_DIR")
	libDir := requiredG4Path(t, "SBXR_LIB_DIR")

	binDir := filepath.Join(root, "install", "bin")
	payloadDir := filepath.Join(root, "install", "libexec", "sbxr")

	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(payloadDir, 0o700); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(binDir, "sbxr")
	copyG4File(t, sourceBinary, binary, 0o700)

	libkrun := "libkrun.so.1"
	if runtime.GOOS == "darwin" {
		libkrun = "libkrun.1.dylib"
	}

	copyG4File(t, filepath.Join(libDir, libkrun), filepath.Join(payloadDir, libkrun), 0o600)

	for _, name := range []string{"kernel", "initramfs.cpio", "root.ext4", "manifest.json"} {
		copyG4File(t, filepath.Join(imageDir, name), filepath.Join(payloadDir, name), 0o600)
	}

	return binary
}

func g4UnitExecutable(t *testing.T, root, binary string) string {
	t.Helper()

	wrapper := os.Getenv("SBXR_VM_UNIT_WRAPPER")
	if wrapper == "" {
		return binary
	}

	wrapper = requiredG4Path(t, "SBXR_VM_UNIT_WRAPPER")
	unitExecutable := filepath.Join(root, "install", "bin", "sbxr-unit")
	script := "#!/bin/sh\nexec " + shellQuote(wrapper) + " " + shellQuote(binary) + ` "$@"` + "\n"

	if err := os.WriteFile(unitExecutable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return unitExecutable
}

func copyG4File(t *testing.T, source, destination string, mode os.FileMode) {
	t.Helper()

	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()

	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()

		t.Fatal(err)
	}

	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}

func requiredG4Path(t *testing.T, name string) string {
	t.Helper()

	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required by G4", name)
	}

	path, err := filepath.Abs(value)
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func shortG4Dir(t *testing.T) string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	dir, err := os.MkdirTemp(home, ".sbxr-g4-") //nolint:usetesting // t.TempDir may be below world-writable /tmp.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove G4 directory: %v", err)
		}
	})

	return dir
}

func g4RuntimeRoot(home, runtimeHome string) string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, ".sbxr", "run")
	}

	return filepath.Join(runtimeHome, "sbxr")
}

func g4DaemonSocket(home, runtimeHome string) string {
	return filepath.Join(g4RuntimeRoot(home, runtimeHome), "daemon.sock")
}

func waitG4RPC(t *testing.T, socketPath string, timeout time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error

	for {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		if err == nil {
			_ = conn.Close()
			return
		}

		lastErr = err

		select {
		case <-ctx.Done():
			t.Fatalf("wait for daemon socket %s: %v; last error: %v", socketPath, ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func g4Call(t *testing.T, socketPath string, id jsonrpc.ID, method api.Method, params, result any) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}

	if err := jsonrpc.NewWriter(conn).WriteRequest(id, method, params); err != nil {
		t.Fatal(err)
	}

	if err := jsonrpc.NewReader(conn).ReadResponse(id, result); err != nil {
		t.Fatal(err)
	}
}

func waitG4DaemonRestart(t *testing.T, manager *unit.Manager, socketPath string, oldPID int) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), g4RestartTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		status, err := manager.Status(ctx)
		if err == nil && status.Running && status.PID != 0 && status.PID != oldPID {
			var daemonStatus api.DaemonStatusResult
			if g4TryCall(socketPath, 20, api.MethodDaemonStatus, api.DaemonStatusRequest{}, &daemonStatus) == nil &&
				daemonStatus.PID == status.PID {
				return status.PID
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("unit did not restart daemon PID %d: %v", oldPID, ctx.Err())
		case <-ticker.C:
		}
	}
}

func g4TryCall(socketPath string, id jsonrpc.ID, method api.Method, params, result any) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	if err != nil {
		return fmt.Errorf("dial G4 daemon socket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	if err := jsonrpc.NewWriter(conn).WriteRequest(id, method, params); err != nil {
		return fmt.Errorf("write G4 RPC request: %w", err)
	}

	if err := jsonrpc.NewReader(conn).ReadResponse(id, result); err != nil {
		return fmt.Errorf("read G4 RPC response: %w", err)
	}

	return nil
}

func waitG4HostRunning(t *testing.T, socketPath string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), g4RestartTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		var status api.HostStatusResult

		err := g4TryCall(socketPath, 21, api.MethodHostStatus, api.HostStatusRequest{Name: "g4"}, &status)
		if err == nil && status.Host.State == api.HostStateRunning {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("host VM was not adopted: %v; last status: %+v; error: %v", ctx.Err(), status, err)
		case <-ticker.C:
		}
	}
}

func waitG4Guest(t *testing.T, socketPath string) guestapi.InfoResponse {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), g4BootTimeout)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	client := guestclient.New(socketPath)

	var lastErr error

	for {
		info, err := client.Info(ctx)
		if err == nil && info.BootID != "" && info.SystemdState != "initializing" && info.SystemdState != "starting" {
			return info
		}

		lastErr = err

		select {
		case <-ctx.Done():
			t.Fatalf("wait for guest Info: %v; last error: %v", ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func runG4Probe(t *testing.T, socketPath, address string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	shell, err := guestclient.New(socketPath).OpenShell(ctx, guestapi.ShellResize{Rows: 24, Columns: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shell.Close() }()

	command := "/usr/libexec/sbxr/vm-probe connect " + shellQuote(address) + " && echo SBXR_G4_EGRESS_OK\nexit\n"
	if _, err := io.WriteString(shell, command); err != nil {
		t.Fatal(err)
	}

	output, err := io.ReadAll(shell)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(output), "SBXR_G4_EGRESS_OK") {
		t.Fatalf("guest egress probe failed:\n%s", output)
	}
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func waitG4ProcessGone(t *testing.T, identity state.ProcessIdentity) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), g4StopTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		if state.VerifyProcess(identity) != nil {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("%s process PID %d survived unit stop", identity.Kind, identity.PID)
		case <-ticker.C:
		}
	}
}

func requireG4DaemonGone(t *testing.T, pid int) {
	t.Helper()

	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("find daemon process %d after unit stop: %v", pid, err)
	}

	err = process.Signal(syscall.Signal(0))
	if err == nil {
		t.Fatalf("daemon process %d remains after unit stop", pid)
	}

	if !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("check daemon process %d after unit stop: %v", pid, err)
	}
}

type g4EchoServer struct {
	listener net.Listener
}

func startG4EchoServer(t *testing.T, address netip.Addr) *g4EchoServer {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort(address.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}

	server := &g4EchoServer{listener: listener}

	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	return server
}

func (server *g4EchoServer) address() string {
	return server.listener.Addr().String()
}

func g4HostAddress(t *testing.T) netip.Addr {
	t.Helper()

	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}

	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		addresses, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}

		for _, value := range addresses {
			prefix, err := netip.ParsePrefix(value.String())
			if err == nil && prefix.Addr().Is4() && !prefix.Addr().IsLinkLocalUnicast() {
				return prefix.Addr()
			}
		}
	}

	t.Fatal("physical host has no non-loopback IPv4 address")

	return netip.Addr{}
}
