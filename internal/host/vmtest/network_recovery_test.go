//go:build vm

package vmtest

import (
	"bufio"
	"context"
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/fdkeeper"
	"github.com/albertsko/sbxr/internal/host/network/link"
	networkstack "github.com/albertsko/sbxr/internal/host/network/stack"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

const ownerReadyTimeout = 30 * time.Second

func TestNetworkRecovery(t *testing.T) { //nolint:paralleltest // One VM test owns the host virtualization resources.
	env := loadEnvironment(t)
	workDir := shortVMTempDir(t)
	dataPath := createDataDisk(t, workDir, "network-data.ext4")

	allowed := startEchoServer(t, hostAddress(t))
	denied := startEchoServer(t, hostAddress(t))

	keeperFile, vmFile := socketPair(t)
	keeper := startKeeper(t, env, workDir, keeperFile)
	owner := startNetworkOwner(t, env, "network-owner-first", keeper.socketPath, allowed.address())

	vm := startVM(t, env, vmOptions{
		name:     "network-recovery",
		dataPath: dataPath,
		cmdline:  dataInitCmdline,
		netFile:  vmFile,
	})
	before := waitForGuest(t, vm)
	assertGuestInfo(t, before)
	collectJournal(t, env, vm, "current")

	requireGuestCommand(t, vm, "/usr/libexec/sbxr/vm-probe connect "+shellQuote(allowed.address()))

	traffic := startGuestTraffic(t, vm, allowed.address())
	waitForConnections(t, allowed, allowed.count.Load()+3)

	owner.kill(t)
	allowed.waitUntilQuiet(t, 300*time.Millisecond)
	allowed.assertNoConnections(t, time.Second)

	detached, err := vm.client.Info(t.Context())
	if err != nil {
		t.Fatalf("get guest Info while network owner is absent: %v", err)
	}

	if detached.BootID != before.BootID {
		t.Fatalf("guest boot ID changed after network owner SIGKILL: %q then %q", before.BootID, detached.BootID)
	}

	replacement := startNetworkOwner(
		t,
		env,
		"network-owner-replacement",
		keeper.socketPath,
		allowed.address(),
	)
	waitForConnections(t, allowed, allowed.count.Load()+1)
	requireGuestCommand(t, vm, "/usr/libexec/sbxr/vm-probe connect "+shellQuote(allowed.address()))

	deniedResult := runGuestCommand(t, vm, "/usr/libexec/sbxr/vm-probe connect "+shellQuote(denied.address()))
	if deniedResult.err != nil {
		t.Fatalf("run denied guest probe: %v; output:\n%s", deniedResult.err, deniedResult.output)
	}

	if deniedResult.status == 0 {
		t.Fatalf("guest reached denied destination %s", denied.address())
	}

	denied.assertNoConnections(t, 500*time.Millisecond)

	after, err := vm.client.Info(t.Context())
	if err != nil {
		t.Fatalf("get guest Info after network recovery: %v", err)
	}

	if after.BootID != before.BootID {
		t.Fatalf("guest boot ID changed across network recovery: %q then %q", before.BootID, after.BootID)
	}

	if err := traffic.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Errorf("close guest traffic shell: %v", err)
	}

	collectJournal(t, env, vm, "current")
	shutdownVM(t, vm)
	assertCleanShutdown(t, readConsole(t, vm))

	replacement.kill(t)
	keeper.stop(t)
}

// TestNetworkOwnerProcess is selected only in the unrelated helper process.
func TestNetworkOwnerProcess(t *testing.T) { //nolint:paralleltest // This test is a dedicated process.
	if os.Getenv("SBXR_VMTEST_NETWORK_OWNER") != "1" {
		t.Fatal("network owner helper must run in its dedicated process")
	}

	socketPath := os.Getenv("SBXR_VMTEST_KEEPER_SOCKET")
	allowed := os.Getenv("SBXR_VMTEST_ALLOWED_ADDRESS")

	statusFD, err := strconv.Atoi(os.Getenv("SBXR_VMTEST_STATUS_FD"))
	if err != nil {
		t.Fatal(err)
	}

	status := os.NewFile(uintptr(statusFD), "network-owner-status")
	if status == nil {
		t.Fatal("open network owner status descriptor")
	}

	lease := acquireLease(t, socketPath)

	endpoint, err := link.New(link.Options{LinkAddress: link.GatewayMAC})
	if err != nil {
		t.Fatal(err)
	}

	if err := endpoint.AttachDescriptor(lease.File()); err != nil {
		t.Fatal(err)
	}

	stack, err := networkstack.New(t.Context(), networkstack.Options{
		Link:     endpoint,
		Dialer:   &gateDialer{allowed: allowed},
		Resolver: rejectingResolver{},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := endpoint.SetState(link.StateActive); err != nil {
		t.Fatal(err)
	}

	if _, err := fmt.Fprintln(status, "ready"); err != nil {
		t.Fatal(err)
	}

	if err := status.Close(); err != nil {
		t.Fatal(err)
	}

	<-t.Context().Done()
	runtime.KeepAlive(lease)
	stack.Close()
}

func acquireLease(t *testing.T, socketPath string) *fdkeeper.Lease {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), ownerReadyTimeout)
	defer cancel()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		lease, err := fdkeeper.Acquire(ctx, socketPath)
		if err == nil {
			return lease
		}

		if !errors.Is(err, fdkeeper.ErrOwnerActive) {
			t.Fatal(err)
		}

		select {
		case <-ctx.Done():
			t.Fatalf("wait for descriptor keeper lease: %v", ctx.Err())
		case <-ticker.C:
		}
	}
}

type gateDialer struct {
	allowed string
	dialer  net.Dialer
}

func (d *gateDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp4" || address != d.allowed {
		return nil, fmt.Errorf("destination %s %s is denied", network, address)
	}

	conn, err := d.dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial allowed destination: %w", err)
	}

	return conn, nil
}

type rejectingResolver struct{}

func (rejectingResolver) Resolve(context.Context, networkstack.DNSQuery) ([]byte, error) {
	return nil, errors.New("DNS is denied by the recovery gate")
}

type helperProcess struct {
	name     string
	command  *exec.Cmd
	done     chan error
	log      *os.File
	finished bool
}

func startNetworkOwner(
	t *testing.T,
	env testEnvironment,
	name, keeperSocket, allowed string,
) *helperProcess {
	t.Helper()

	statusReader, statusWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(env.artifactDir, name+".log")

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		_ = statusReader.Close()
		_ = statusWriter.Close()

		t.Fatal(err)
	}

	command := exec.CommandContext(
		t.Context(),
		os.Args[0],
		"-test.run=^TestNetworkOwnerProcess$",
		"-test.timeout=0",
		"-test.v",
	)

	command.Env = append(os.Environ(),
		"SBXR_VMTEST_NETWORK_OWNER=1",
		"SBXR_VMTEST_KEEPER_SOCKET="+keeperSocket,
		"SBXR_VMTEST_ALLOWED_ADDRESS="+allowed,
		"SBXR_VMTEST_STATUS_FD=3",
	)
	command.ExtraFiles = []*os.File{statusWriter}
	command.Stdout = logFile
	command.Stderr = logFile

	if err := command.Start(); err != nil {
		_ = statusReader.Close()
		_ = statusWriter.Close()
		_ = logFile.Close()

		t.Fatal(err)
	}

	if err := statusWriter.Close(); err != nil {
		_ = command.Process.Kill()

		t.Fatal(err)
	}

	process := &helperProcess{
		name:     name,
		command:  command,
		done:     make(chan error, 1),
		log:      logFile,
		finished: false,
	}
	go func() {
		process.done <- command.Wait()
	}()

	t.Cleanup(func() {
		if process.finished {
			return
		}

		_ = process.command.Process.Kill()
		<-process.done
		_ = process.log.Close()
	})

	waitForOwnerReady(t, process, statusReader, logPath)

	return process
}

func waitForOwnerReady(t *testing.T, process *helperProcess, status *os.File, logPath string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), ownerReadyTimeout)
	defer cancel()

	ready := make(chan string, 1)

	go func() {
		line, _ := bufio.NewReader(status).ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()

	select {
	case value := <-ready:
		_ = status.Close()

		if value != "ready" {
			log, _ := os.ReadFile(logPath)
			t.Fatalf("%s readiness = %q, want ready; log:\n%s", process.name, value, log)
		}
	case err := <-process.done:
		process.finished = true
		_ = status.Close()
		_ = process.log.Close()
		log, _ := os.ReadFile(logPath)
		t.Fatalf("%s exited before readiness: %v; log:\n%s", process.name, err, log)
	case <-ctx.Done():
		_ = status.Close()
		log, _ := os.ReadFile(logPath)
		t.Fatalf("wait for %s readiness: %v; log:\n%s", process.name, ctx.Err(), log)
	}
}

func (process *helperProcess) kill(t *testing.T) {
	t.Helper()

	if process.finished {
		t.Fatalf("%s already exited", process.name)
	}

	if err := process.command.Process.Kill(); err != nil {
		t.Fatalf("SIGKILL %s: %v", process.name, err)
	}

	err := <-process.done

	process.finished = true
	if err == nil {
		t.Fatalf("%s exited successfully after SIGKILL", process.name)
	}

	if err := process.log.Close(); err != nil {
		t.Errorf("close %s log: %v", process.name, err)
	}
}

type keeperProcess struct {
	*helperProcess
	socketPath string
}

func startKeeper(
	t *testing.T,
	env testEnvironment,
	workDir string,
	file *os.File,
) *keeperProcess {
	t.Helper()

	socketPath := filepath.Join(workDir, "keeper", "network.sock")
	logPath := filepath.Join(env.artifactDir, "network-keeper.log")

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), env.vmBinary, "__netkeep", socketPath, "3")
	command.ExtraFiles = []*os.File{file}
	command.Stdout = logFile

	command.Stderr = logFile
	if err := command.Start(); err != nil {
		_ = logFile.Close()

		t.Fatal(err)
	}

	if err := file.Close(); err != nil {
		_ = command.Process.Kill()

		t.Fatal(err)
	}

	process := &helperProcess{
		name:     "network keeper",
		command:  command,
		done:     make(chan error, 1),
		log:      logFile,
		finished: false,
	}
	go func() {
		process.done <- command.Wait()
	}()

	t.Cleanup(func() {
		if process.finished {
			return
		}

		_ = process.command.Process.Kill()
		<-process.done
		_ = process.log.Close()
	})

	waitForSocket(t, process, socketPath, logPath)

	return &keeperProcess{helperProcess: process, socketPath: socketPath}
}

func waitForSocket(t *testing.T, process *helperProcess, socketPath, logPath string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), ownerReadyTimeout)
	defer cancel()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		info, err := os.Lstat(socketPath)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			return
		}

		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}

		select {
		case processErr := <-process.done:
			process.finished = true
			_ = process.log.Close()
			log, _ := os.ReadFile(logPath)
			t.Fatalf("%s exited before socket readiness: %v; log:\n%s", process.name, processErr, log)
		case <-ctx.Done():
			t.Fatalf("wait for %s socket: %v", process.name, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (keeper *keeperProcess) stop(t *testing.T) {
	t.Helper()

	if keeper.finished {
		t.Fatalf("%s already exited", keeper.name)
	}

	if err := keeper.command.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("stop %s: %v", keeper.name, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	select {
	case err := <-keeper.done:
		keeper.finished = true
		if err != nil {
			t.Fatalf("%s exited: %v", keeper.name, err)
		}

		if err := keeper.log.Close(); err != nil {
			t.Errorf("close %s log: %v", keeper.name, err)
		}
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", keeper.name, ctx.Err())
	}
}

type echoServer struct {
	listener net.Listener
	count    atomic.Uint64
	accepted chan struct{}
	done     chan struct{}
	wg       sync.WaitGroup
}

func startEchoServer(t *testing.T, ip netip.Addr) *echoServer {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(
		t.Context(),
		"tcp4",
		net.JoinHostPort(ip.String(), "0"),
	)
	if err != nil {
		t.Fatal(err)
	}

	server := &echoServer{
		listener: listener,
		accepted: make(chan struct{}, 1024),
		done:     make(chan struct{}),
		wg:       sync.WaitGroup{},
	}
	server.wg.Go(func() {
		defer close(server.done)

		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			server.count.Add(1)

			select {
			case server.accepted <- struct{}{}:
			default:
			}

			server.wg.Go(func() {
				defer func() { _ = conn.Close() }()

				_, _ = io.Copy(conn, conn)
			})
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()

		<-server.done
		server.wg.Wait()
	})

	return server
}

func (server *echoServer) address() string {
	return server.listener.Addr().String()
}

func (server *echoServer) waitUntilQuiet(t *testing.T, quiet time.Duration) {
	t.Helper()

	timer := time.NewTimer(quiet)
	defer timer.Stop()

	for {
		select {
		case <-server.accepted:
			timer.Reset(quiet)
		case <-timer.C:
			return
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
}

func (server *echoServer) assertNoConnections(t *testing.T, duration time.Duration) {
	t.Helper()

	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-server.accepted:
		t.Fatalf("%s accepted a connection while egress must be closed", server.address())
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
}

func waitForConnections(t *testing.T, server *echoServer, count uint64) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for server.count.Load() < count {
		select {
		case <-server.accepted:
		case <-ctx.Done():
			t.Fatalf("wait for %s to accept %d connections: %v; accepted %d",
				server.address(), count, ctx.Err(), server.count.Load())
		}
	}
}

func startGuestTraffic(t *testing.T, vm *runningVM, address string) io.Closer {
	t.Helper()

	shell, err := vm.client.OpenShell(t.Context(), guestapi.ShellResize{Rows: 24, Columns: 80})
	if err != nil {
		t.Fatal(err)
	}

	command := "stty -echo\nexec /usr/libexec/sbxr/vm-probe traffic " + shellQuote(address) + "\n"
	if err := writeFull(shell, []byte(command)); err != nil {
		_ = shell.Close()

		t.Fatal(err)
	}

	t.Cleanup(func() { _ = shell.Close() })

	return shell
}

func socketPair(t *testing.T) (*os.File, *os.File) {
	t.Helper()

	descriptors, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}

	return os.NewFile(uintptr(descriptors[0]), "keeper-unixgram"),
		os.NewFile(uintptr(descriptors[1]), "vm-unixgram")
}
