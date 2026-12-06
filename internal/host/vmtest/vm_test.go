//go:build vm

package vmtest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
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
	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	bootTimeout        = 8 * time.Minute
	commandTimeout     = 8 * time.Minute
	trustRecoveryBound = 30 * time.Second
	dataInitCmdline    = "sbxr.data_init=blank"
)

func TestDockerOnBoot(t *testing.T) { //nolint:paralleltest // One VM test owns the host virtualization resources.
	env := loadEnvironment(t)
	workDir := shortVMTempDir(t)
	dataPath := createDataDisk(t, workDir, "data.ext4")

	first := bootAndInspect(t, env, vmOptions{
		name:     "docker-first",
		dataPath: dataPath,
		cmdline:  dataInitCmdline,
	})
	assertConsole(t, first.console, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_WRITTEN")

	second := bootAndInspect(t, env, vmOptions{
		name:     "docker-second",
		dataPath: dataPath,
	})
	assertConsole(t, second.console, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_PERSISTED")

	if first.machineID != second.machineID {
		t.Fatalf("machine ID changed across reboot: %q then %q", first.machineID, second.machineID)
	}

	if first.info.BootID == second.info.BootID {
		t.Fatalf("both boots reported the same boot ID %q", first.info.BootID)
	}

	freshPath := createDataDisk(t, workDir, "fresh-data.ext4")
	fresh := bootAndInspect(t, env, vmOptions{
		name:     "docker-fresh-data",
		dataPath: freshPath,
		cmdline:  dataInitCmdline,
	})
	assertConsole(t, fresh.console, "systemd", "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_WRITTEN")

	if fresh.machineID == first.machineID {
		t.Fatalf("separate data disks reported the same machine ID %q", fresh.machineID)
	}
}

//nolint:paralleltest // One VM test owns the host virtualization resources.
func TestGuestPoweroffExitsVM(
	t *testing.T,
) {
	env := loadEnvironment(t)
	workDir := shortVMTempDir(t)
	dataPath := createDataDisk(t, workDir, "poweroff-data.ext4")

	vm := startVM(t, env, vmOptions{
		name:     "guest-poweroff",
		dataPath: dataPath,
		cmdline:  dataInitCmdline,
	})
	info := waitForGuest(t, vm)
	assertGuestInfo(t, info)

	hookCheck := "test ! -e /usr/lib/systemd/system-shutdown/sbxr-poweroff-reset"
	if runtime.GOARCH == "amd64" {
		hookCheck = "test -x /usr/lib/systemd/system-shutdown/sbxr-poweroff-reset"
	}

	requireGuestCommand(t, vm, "set -eu\n"+hookCheck+"\ntest ! -e /run/initramfs/shutdown")

	result := runGuestCommand(t, vm, "poweroff")
	// Shutdown may terminate the shell's poweroff command before the guest finishes exiting.
	// waitForVMExit below still requires the VMM itself to exit successfully.
	if result.err == nil && result.status != 0 && result.status != 128+int(syscall.SIGTERM) {
		t.Fatalf("guest poweroff exited %d; output:\n%s", result.status, result.output)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	waitForVMExit(ctx, t, vm)

	console := readConsole(t, vm)
	assertConsole(t, console, "SBXR_SYSTEMD_BOOT", "SBXR_ROOT_RO", "SBXR_DATA_WRITTEN")
	assertCleanShutdown(t, console)
	t.Logf("guest poweroff: arch=%s, compatibility hook checked, no exitrd, worker exited successfully", runtime.GOARCH)
}

type testEnvironment struct {
	vmBinary    string
	imageDir    string
	libDir      string
	artifactDir string
}

type vmOptions struct {
	name         string
	dataPath     string
	cmdline      string
	netFile      *os.File
	hostSocket   string
	dockerSocket string
}

type bootInspection struct {
	console   string
	info      guestapi.InfoResponse
	machineID string
}

type processResult struct {
	output []byte
	err    error
}

type runningVM struct {
	agentSocket string
	t           *testing.T
	name        string
	consolePath string
	client      *guestclient.Client
	command     *exec.Cmd
	done        chan processResult
	started     time.Time
	finished    bool
}

func bootAndInspect(t *testing.T, env testEnvironment, opts vmOptions) bootInspection {
	t.Helper()

	if opts.hostSocket == "" {
		opts.hostSocket = filepath.Join(shortVMTempDir(t), guestapi.HostSocketName)
	}

	vm := startVM(t, env, opts)
	info := waitForGuest(t, vm)
	assertGuestInfo(t, info)
	collectJournal(t, env, vm, "current")

	dockerInfo := requireGuestCommand(t, vm, `
set -eu
test "$(ps -p 1 -o comm= | tr -d ' ')" = systemd
test "$(findmnt -n -o FSTYPE /etc)" = overlay
test "$(findmnt -n -o FSTYPE /var)" = overlay
docker info --format '{{json .ServerVersion}}'
docker version --format '{{json .Server.Version}}' >/dev/null
docker ps --format '{{.ID}}' >/dev/null
	`)
	t.Logf("%s boot to docker info: %s", opts.name, time.Since(vm.started).Round(time.Millisecond))

	if strings.TrimSpace(dockerInfo) == "" {
		t.Fatal("docker info returned no server version")
	}

	requireGuestCommand(t, vm, `
set -eu
rm -rf /tmp/sbxr-docker-build
mkdir /tmp/sbxr-docker-build
cp /usr/libexec/sbxr/vm-probe /tmp/sbxr-docker-build/probe
cat >/tmp/sbxr-docker-build/Dockerfile <<'EOF'
FROM scratch
COPY probe /probe
ENTRYPOINT ["/probe"]
CMD ["payload"]
EOF
docker build --network=none --tag sbxr-vm-probe:gate /tmp/sbxr-docker-build
`)

	denied := runGuestCommand(t, vm, "docker create --network=none --read-only sbxr-vm-probe:gate")
	if denied.err != nil {
		t.Fatalf("run denied Docker create: %v; output:\n%s", denied.err, denied.output)
	}

	if denied.status == 0 || !strings.Contains(denied.output, "trust snapshot is unavailable") {
		t.Fatalf("Docker create without public trust = status %d, output %q; want static trust-unavailable denial",
			denied.status, denied.output)
	}

	stopTrustHost := startTrustVMHost(t, opts.hostSocket)

	recoveryStarted := time.Now()

	docker := requireGuestCommand(t, vm, `
set -eu
attempts=0
while ! container_id="$(docker create --network=none --read-only sbxr-vm-probe:gate 2>&1)"; do
	case "$container_id" in
	*"trust snapshot is unavailable"*) ;;
	*)
		printf '%s\n' "$container_id" >&2
		exit 1
		;;
	esac
	attempts=$((attempts + 1))
	if test "$attempts" -ge 300; then
		printf '%s\n' "$container_id" >&2
		exit 1
	fi
	sleep 0.1
done
test -n "$container_id"
test "$(docker start --attach "$container_id")" = SBXR_DOCKER_RUN_OK
printf '%s\n' "$container_id" >/tmp/sbxr-vm-probe-container
printf 'SBXR_MACHINE_ID=%s\n' "$(cat /etc/machine-id)"
`)
	if elapsed := time.Since(recoveryStarted); elapsed > trustRecoveryBound {
		t.Fatalf("public trust recovery took %s, want at most %s", elapsed.Round(time.Millisecond), trustRecoveryBound)
	}

	stopTrustHost()
	requireGuestCommand(t, vm, `docker rm "$(cat /tmp/sbxr-vm-probe-container)" >/dev/null`)

	machineID := extractMachineID(t, docker)

	if _, err := strconv.ParseUint(machineID[:16], 16, 64); err != nil {
		t.Fatalf("machine ID = %q, want hexadecimal: %v", machineID, err)
	}

	if _, err := strconv.ParseUint(machineID[16:], 16, 64); err != nil {
		t.Fatalf("machine ID = %q, want hexadecimal: %v", machineID, err)
	}

	collectJournal(t, env, vm, "current")

	if opts.cmdline == "" {
		collectJournal(t, env, vm, "previous")
	}

	shutdownVM(t, vm)

	console := readConsole(t, vm)
	if strings.Contains(console, "SBXR_ROOT_RW") {
		t.Fatalf("%s wrote to the read-only root", opts.name)
	}

	assertCleanShutdown(t, console)

	return bootInspection{
		console:   console,
		info:      info,
		machineID: machineID,
	}
}

type trustVMHostPublisher struct{}

func (trustVMHostPublisher) Admit(
	context.Context,
	string,
	[]guestapi.PortRequest,
) ([]guestapi.AdmittedPort, error) {
	return nil, errors.New("unexpected published-port admission")
}

func (trustVMHostPublisher) Commit(string, string) error {
	return errors.New("unexpected published-port commit")
}

func (trustVMHostPublisher) Abort(string) {}

func (trustVMHostPublisher) Release(string) {}

func (trustVMHostPublisher) Reconcile([]string) {}

func startTrustVMHost(t *testing.T, socketPath string) func() {
	t.Helper()

	server, err := hostapi.New(hostapi.Options{
		SocketPath: socketPath,
		Publisher:  trustVMHostPublisher{},
		TrustSnapshot: func(context.Context) (guestapi.TrustSnapshot, error) {
			return guestapi.TrustSnapshot{
				Generation: 1,
				CAPEM:      roots.PEM(),
				Inject:     false,
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- server.Serve(ctx)
	}()

	stopped := false
	stop := func() {
		if stopped {
			return
		}

		stopped = true

		cancel()

		if err := server.Close(); err != nil {
			t.Error(err)
		}

		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}

	t.Cleanup(stop)

	return stop
}

func loadEnvironment(t *testing.T) testEnvironment {
	t.Helper()

	env := testEnvironment{
		vmBinary:    requiredPath(t, "SBXR_VM_BINARY"),
		imageDir:    requiredPath(t, "SBXR_IMAGE_DIR"),
		libDir:      requiredPath(t, "SBXR_LIB_DIR"),
		artifactDir: requiredPath(t, "SBXR_VM_ARTIFACT_DIR"),
	}
	if err := os.MkdirAll(env.artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}

	return env
}

func startVM(t *testing.T, env testEnvironment, opts vmOptions) *runningVM {
	t.Helper()

	runDir := filepath.Join(shortVMTempDir(t), opts.name)
	if err := os.Mkdir(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	consolePath := filepath.Join(env.artifactDir, opts.name+"-serial.log")
	agentSocket := filepath.Join(runDir, guestapi.AgentSocketName)
	netFD := -1
	mac := ""

	var extraFiles []*os.File

	if opts.netFile != nil {
		netFD = 3
		mac = guestapi.GuestMAC
		extraFiles = []*os.File{opts.netFile}
	}

	vsockPorts := []vmm.VsockPort{
		{Port: guestapi.AgentPort, Path: agentSocket, Listen: true},
	}
	if opts.dockerSocket != "" {
		vsockPorts = append(vsockPorts, vmm.VsockPort{
			Port: guestapi.DockerPort, Path: opts.dockerSocket, Listen: true,
		})
	}

	if opts.hostSocket != "" {
		vsockPorts = append(vsockPorts, vmm.VsockPort{
			Port:   guestapi.HostPort,
			Path:   opts.hostSocket,
			Listen: false,
		})
	}

	cfg := vmm.Config{
		LibDir:    env.libDir,
		Kernel:    filepath.Join(env.imageDir, "kernel"),
		Initramfs: filepath.Join(env.imageDir, "initramfs.cpio"),
		Cmdline:   opts.cmdline,
		CPUs:      2,
		MemoryMiB: 2048,
		Disks: []vmm.Disk{
			{ID: vmm.RootBlockID, Path: filepath.Join(env.imageDir, "root.ext4"), ReadOnly: true},
			{ID: vmm.DataBlockID, Path: opts.dataPath, ReadOnly: false},
		},
		NetFD:       netFD,
		MAC:         mac,
		VsockPorts:  vsockPorts,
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

	command := exec.CommandContext(t.Context(), env.vmBinary, "__vm", configPath)
	command.ExtraFiles = extraFiles

	var output bytes.Buffer

	command.Stdout = &output
	command.Stderr = &output

	started := time.Now()

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	if opts.netFile != nil {
		if err := opts.netFile.Close(); err != nil {
			_ = command.Process.Kill()

			t.Fatal(err)
		}
	}

	vm := &runningVM{
		agentSocket: agentSocket,
		t:           t,
		name:        opts.name,
		consolePath: consolePath,
		client:      guestclient.New(agentSocket),
		command:     command,
		done:        make(chan processResult, 1),
		started:     started,
		finished:    false,
	}
	go func() {
		err := command.Wait()
		vm.done <- processResult{output: append([]byte(nil), output.Bytes()...), err: err}
	}()

	t.Cleanup(func() {
		if vm.finished {
			return
		}

		_ = command.Process.Kill()

		<-vm.done
	})

	return vm
}

func waitForGuest(t *testing.T, vm *runningVM) guestapi.InfoResponse {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), bootTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error

	for {
		console, err := os.ReadFile(vm.consolePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}

		if strings.Contains(string(console), "SBXR_SYSTEMD_READY") {
			info, err := vm.client.Info(ctx)
			if err == nil &&
				info.SystemdState != "initializing" &&
				info.SystemdState != "starting" &&
				info.DockerReady {
				return info
			}

			if err != nil {
				lastErr = err
			} else {
				lastErr = errors.New("guest Info reported Docker is not ready")
			}
		}

		select {
		case result := <-vm.done:
			vm.finished = true
			console, consoleErr := os.ReadFile(vm.consolePath)
			t.Fatalf("%s exited before guest readiness: %v; output: %s; console error: %v; console:\n%s",
				vm.name, result.err, result.output, consoleErr, console)
		case <-ctx.Done():
			t.Fatalf("wait for %s guest readiness: %v; last Info error: %v; console:\n%s",
				vm.name, ctx.Err(), lastErr, readConsole(t, vm))
		case <-ticker.C:
		}
	}
}

func shutdownVM(t *testing.T, vm *runningVM) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if err := vm.client.Shutdown(ctx); err != nil {
		t.Fatalf("shut down %s: %v", vm.name, err)
	}

	waitForVMExit(ctx, t, vm)
}

func waitForVMExit(ctx context.Context, t *testing.T, vm *runningVM) {
	t.Helper()

	select {
	case result := <-vm.done:
		vm.finished = true
		if result.err != nil {
			t.Fatalf("%s exited after shutdown: %v; output: %s; console:\n%s",
				vm.name, result.err, result.output, readConsole(t, vm))
		}
	case <-ctx.Done():
		t.Fatalf("wait for %s shutdown: %v; console:\n%s", vm.name, ctx.Err(), readConsole(t, vm))
	}
}

type guestCommandResult struct {
	output string
	status int
	err    error
}

func requireGuestCommand(t *testing.T, vm *runningVM, command string) string {
	t.Helper()

	result := runGuestCommand(t, vm, command)
	if result.err != nil {
		t.Fatalf("run guest command: %v; output:\n%s", result.err, result.output)
	}

	if result.status != 0 {
		t.Fatalf("guest command exited %d; output:\n%s", result.status, result.output)
	}

	return result.output
}

func runGuestCommand(t *testing.T, vm *runningVM, command string) guestCommandResult {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), commandTimeout)
	defer cancel()

	shell, err := vm.client.OpenShell(ctx, guestapi.ShellResize{Rows: 40, Columns: 160})
	if err != nil {
		return guestCommandResult{status: -1, err: err}
	}
	defer func() { _ = shell.Close() }()

	const (
		markerPrefix = "__SBXR_COMMAND_"
		beginMarker  = markerPrefix + "BEGIN__"
		statusMarker = markerPrefix + "STATUS__"
	)

	script := "stty -echo\nprintf '\\n%s%s\\n' " + shellQuote(markerPrefix) + " 'BEGIN__'\n/bin/bash -c " +
		shellQuote(command) + "\nstatus=$?\nprintf '\\n%s%s%d\\n' " + shellQuote(markerPrefix) +
		" 'STATUS__' \"$status\"\nread -r _; exit\n"
	if err := writeFull(shell, []byte(script)); err != nil {
		return guestCommandResult{status: -1, err: err}
	}

	output, err := readGuestCommandOutput(shell, statusMarker)

	text := strings.ReplaceAll(output, "\r", "")
	if err != nil {
		return guestCommandResult{output: text, status: -1, err: err}
	}

	statusAt := strings.LastIndex(text, statusMarker)
	if statusAt < 0 {
		return guestCommandResult{
			output: text,
			status: -1,
			err:    errors.New("guest shell output lacks command markers"),
		}
	}

	begin := strings.LastIndex(text[:statusAt], beginMarker)
	if begin < 0 {
		return guestCommandResult{
			output: text,
			status: -1,
			err:    errors.New("guest shell output lacks command markers"),
		}
	}

	bodyStart := begin + len(beginMarker)
	statusText := strings.TrimSpace(strings.SplitN(text[statusAt+len(statusMarker):], "\n", 2)[0])

	status, err := strconv.Atoi(statusText)
	if err != nil {
		return guestCommandResult{
			output: text,
			status: -1,
			err:    fmt.Errorf("parse guest command status %q: %w", statusText, err),
		}
	}

	return guestCommandResult{
		output: strings.TrimSpace(text[bodyStart:statusAt]),
		status: status,
		err:    nil,
	}
}

func readGuestCommandOutput(shell io.ReadWriter, statusMarker string) (string, error) {
	reader := bufio.NewReader(shell)

	var output strings.Builder

	for {
		line, err := reader.ReadString('\n')
		output.WriteString(line)

		if strings.Contains(line, statusMarker) {
			if err := writeFull(shell, []byte("\n")); err != nil {
				return output.String(), err
			}

			remaining, err := io.ReadAll(reader)
			if _, writeErr := output.Write(remaining); writeErr != nil {
				return output.String(), writeErr
			}

			return output.String(), err
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				return output.String(), nil
			}

			return output.String(), err
		}
	}
}

func collectJournal(t *testing.T, env testEnvironment, vm *runningVM, boot string) {
	t.Helper()

	flag := "-b"
	if boot == "previous" {
		flag = "-b -1"
	}

	result := runGuestCommand(t, vm, "journalctl --no-pager --output=short-monotonic "+flag)

	path := filepath.Join(env.artifactDir, vm.name+"-"+boot+"-journal.log")
	if err := os.WriteFile(path, []byte(result.output), 0o600); err != nil {
		t.Errorf("write %s journal artifact: %v", boot, err)
	}

	if result.err != nil || result.status != 0 {
		t.Errorf("collect %s journal: status %d: %v", boot, result.status, result.err)
	}
}

func createDataDisk(t *testing.T, dir, name string) string {
	t.Helper()

	path := filepath.Join(dir, name)

	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if err := file.Truncate(8 << 30); err != nil {
		_ = file.Close()

		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	return path
}

func requiredPath(t *testing.T, name string) string {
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

func readConsole(t *testing.T, vm *runningVM) string {
	t.Helper()

	console, err := os.ReadFile(vm.consolePath)
	if err != nil {
		t.Fatalf("read %s console: %v", vm.name, err)
	}

	return string(console)
}

func assertGuestInfo(t *testing.T, info guestapi.InfoResponse) {
	t.Helper()

	if info.BootID == "" {
		t.Fatal("guest Info returned an empty boot ID")
	}

	if !info.DockerReady {
		t.Fatal("guest Info reported Docker is not ready")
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
		t.Fatalf("guest systemd state = %q, want running or degraded; failed units: %v",
			info.SystemdState, info.SystemdFailures)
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

func assertCleanShutdown(t *testing.T, console string) {
	t.Helper()

	for line := range strings.Lines(console) {
		if strings.Contains(line, "Failed unmounting") {
			t.Fatalf("guest failed to unmount a filesystem during shutdown:\n%s", console)
		}
	}
}

func extractMachineID(t *testing.T, output string) string {
	t.Helper()

	const prefix = "SBXR_MACHINE_ID="

	start := strings.LastIndex(output, prefix)
	if start < 0 || len(output) < start+len(prefix)+32 {
		t.Fatalf("guest output lacks a machine ID marker:\n%s", output)
	}

	return output[start+len(prefix) : start+len(prefix)+32]
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write full buffer: %w", err)
		}

		if n == 0 {
			return io.ErrShortWrite
		}

		data = data[n:]
	}

	return nil
}

func hostAddress(t *testing.T) netip.Addr {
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

		for _, address := range addresses {
			prefix, err := netip.ParsePrefix(address.String())
			if err != nil {
				continue
			}

			ip := prefix.Addr().Unmap()
			if !ip.Is4() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}

			return ip
		}
	}

	t.Fatal("physical host has no non-loopback IPv4 address")

	return netip.Addr{}
}
