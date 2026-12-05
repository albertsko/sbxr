//go:build vm

package guestproxytest

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	vmBootTimeout    = 8 * time.Minute
	vmCommandTimeout = 5 * time.Minute
)

//nolint:paralleltest // One VM test owns host virtualization resources.
func TestVMDockerPublishedPortLifecycle(
	t *testing.T,
) {
	environment := loadVMEnvironment(t)
	workDir := shortVMDirectory(t)
	hostSocket := filepath.Join(workDir, guestapi.HostSocketName)

	hostAPI := newTestHostAPI(t, hostSocket)
	hostAPI.start(t.Context())

	vm := startProxyVM(t, environment, workDir, hostSocket)

	info := waitForProxyGuest(t, vm)
	if !info.DockerReady {
		t.Fatalf("guest reports Docker is not ready: %#v", info)
	}

	relaySocket := func(label string) string {
		socket := filepath.Join(workDir, label+".sock")
		startTestDockerRelay(t, socket, vm.dockerSocket)

		return socket
	}
	assertDockerHalfClose(t, relaySocket("ping"))

	docker := testDockerCommand{
		t:      t,
		path:   requiredExecutable(t, "docker"),
		socket: relaySocket("import"),
	}
	artifacts := buildPortTestArtifacts(t, environment.repository, workDir)
	importPortTestImage(docker, artifacts.rootFS)

	output := runGuestShell(t, vm.agent, `
set -eu
id=$(docker run -d -p 127.0.0.1::80 sbxr-port-test:vm)
port=$(docker inspect --format '{{(index (index .NetworkSettings.Ports "80/tcp") 0).HostPort}}' "$id")
printf 'SBXR_CONTAINER_ID=%s\n' "$id"
printf 'SBXR_HOST_PORT=%s\n' "$port"
docker rm -f "$id" >/dev/null
printf 'SBXR_RELEASED=%s\n' "$id"
`)

	assertPortLifecycle(
		t,
		hostAPI,
		output,
		"SBXR_CONTAINER_ID=",
		"SBXR_HOST_PORT=",
		"SBXR_RELEASED=",
	)

	docker.socket = relaySocket("attach")
	testStreamedDockerWorkflows(t, docker, artifacts.buildDir, vm.dockerSocket)

	shutdownProxyVM(t, vm)
	hostAPI.stop()

	if err := hostAPI.wait(); err != nil {
		t.Fatal(err)
	}
}

func assertPortLifecycle(
	t *testing.T,
	hostAPI *testHostAPI,
	output string,
	containerMarker string,
	portMarker string,
	releasedMarker string,
) {
	t.Helper()

	containerID := markerValue(t, output, containerMarker)
	hostPortText := markerValue(t, output, portMarker)

	releasedID := markerValue(t, output, releasedMarker)
	if releasedID != containerID {
		t.Fatalf("released container = %q, want %q; shell output:\n%s", releasedID, containerID, output)
	}

	hostPort, err := strconv.ParseUint(hostPortText, 10, 16)
	if err != nil || hostPort == 0 {
		t.Fatalf("guest host port = %q, want a nonzero port; shell output:\n%s", hostPortText, output)
	}

	lifecycle := hostAPI.waitLifecycle(t, containerID)
	if uint64(lifecycle.hostPort) != hostPort {
		t.Fatalf("admitted host port = %d, Docker inspect reported %d", lifecycle.hostPort, hostPort)
	}

	assertLoopbackPortReleased(t, lifecycle.hostPort)
}

type vmEnvironment struct {
	binary     string
	imageDir   string
	libDir     string
	repository string
}

type proxyVM struct {
	agent        *guestclient.Client
	command      *exec.Cmd
	consolePath  string
	dockerSocket string
	done         chan error
	stopped      bool
}

type portTestArtifacts struct {
	buildDir string
	rootFS   []byte
}

type testDockerCommand struct {
	t      *testing.T
	path   string
	socket string
}

type testDockerRelay struct {
	listener net.Listener
	target   string
	cancel   context.CancelFunc
	done     chan error
}

type testRelayResult struct {
	err              error
	requestReadReset bool
}

func loadVMEnvironment(t *testing.T) vmEnvironment {
	t.Helper()

	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate VM test source")
	}

	return vmEnvironment{
		binary:     requiredVMPath(t, "SBXR_VM_BINARY"),
		imageDir:   requiredVMPath(t, "SBXR_IMAGE_DIR"),
		libDir:     requiredVMPath(t, "SBXR_LIB_DIR"),
		repository: filepath.Clean(filepath.Join(filepath.Dir(source), "..", "..", "..")),
	}
}

func startProxyVM(
	t *testing.T,
	environment vmEnvironment,
	workDir string,
	hostSocket string,
) *proxyVM {
	t.Helper()

	consolePath := filepath.Join(workDir, "console.log")
	agentSocket := filepath.Join(workDir, guestapi.AgentSocketName)
	dockerSocket := filepath.Join(workDir, guestapi.DockerSocketName)
	dataPath := createVMDataDisk(t, workDir)

	config := vmm.Config{
		LibDir:       environment.libDir,
		Kernel:       filepath.Join(environment.imageDir, "kernel"),
		KernelFormat: vmKernelFormat(),
		Initramfs:    filepath.Join(environment.imageDir, "initramfs.cpio"),
		Cmdline:      "sbxr.data_init=blank",
		CPUs:         2,
		MemoryMiB:    2048,
		Disks: []vmm.Disk{
			{ID: vmm.RootBlockID, Path: filepath.Join(environment.imageDir, "root.ext4"), ReadOnly: true},
			{ID: vmm.DataBlockID, Path: dataPath, ReadOnly: false},
		},
		NetFD: -1,
		MAC:   "",
		VsockPorts: []vmm.VsockPort{
			{Port: guestapi.AgentPort, Path: agentSocket, Listen: true},
			{Port: guestapi.HostPort, Path: hostSocket, Listen: false},
			{Port: guestapi.DockerPort, Path: dockerSocket, Listen: true},
		},
		ConsolePath: consolePath,
	}

	configData, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	configPath := filepath.Join(workDir, "vm.json")
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	//nolint:noctx // Cleanup terminates this VM process.
	command := exec.Command(
		environment.binary,
		"__vm",
		configPath,
	)

	var output bytes.Buffer

	command.Stdout = &output
	command.Stderr = &output

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	vm := &proxyVM{
		agent:        guestclient.New(agentSocket),
		command:      command,
		consolePath:  consolePath,
		dockerSocket: dockerSocket,
		done:         make(chan error, 1),
		stopped:      false,
	}
	go func() {
		vm.done <- command.Wait()
	}()

	t.Cleanup(func() {
		if vm.stopped {
			return
		}

		_ = command.Process.Kill()
		err := <-vm.done
		t.Logf(
			"forced VM stop: %v; sbxr output:\n%s\nconsole:\n%s",
			err,
			output.String(),
			readVMConsole(vm.consolePath),
		)
	})

	return vm
}

func waitForProxyGuest(t *testing.T, vm *proxyVM) guestapi.InfoResponse {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), vmBootTimeout)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error

	for {
		info, err := vm.agent.Info(ctx)
		if err == nil && info.DockerReady {
			return info
		}

		if err != nil {
			lastErr = err
		}

		select {
		case <-ctx.Done():
			t.Fatalf(
				"wait for guest Docker proxy: %v; last error: %v; console:\n%s",
				ctx.Err(),
				lastErr,
				readVMConsole(vm.consolePath),
			)
		case <-ticker.C:
		}
	}
}

func runGuestShell(t *testing.T, client *guestclient.Client, script string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), vmCommandTimeout)
	defer cancel()

	shell, err := client.OpenShell(ctx, guestapi.ShellResize{Rows: 24, Columns: 120})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shell.Close() }()

	if _, err := io.WriteString(shell, script+"\nexit\n"); err != nil {
		t.Fatal(err)
	}

	output, err := io.ReadAll(shell)
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}

	return string(output)
}

func shutdownProxyVM(t *testing.T, vm *proxyVM) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	if err := vm.agent.Shutdown(ctx); err != nil {
		t.Fatalf("shut down guest: %v; console:\n%s", err, readVMConsole(vm.consolePath))
	}

	waitVMExit(ctx, t, vm)
}

func waitVMExit(ctx context.Context, t *testing.T, vm *proxyVM) {
	t.Helper()

	select {
	case err := <-vm.done:
		vm.stopped = true
		if err != nil {
			t.Fatalf("VM exited with an error: %v; console:\n%s", err, readVMConsole(vm.consolePath))
		}
	case <-ctx.Done():
		t.Fatalf("wait for VM exit: %v; console:\n%s", ctx.Err(), readVMConsole(vm.consolePath))
	}
}

func createVMDataDisk(t *testing.T, workDir string) string {
	t.Helper()

	path := filepath.Join(workDir, "data.ext4")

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

func buildPortTestArtifacts(t *testing.T, repository, workDir string) portTestArtifacts {
	t.Helper()

	buildDir := filepath.Join(workDir, "port-test-image")
	if err := os.Mkdir(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}

	serverPath := filepath.Join(buildDir, "server")

	ctx, cancel := context.WithTimeout(t.Context(), vmCommandTimeout)
	defer cancel()

	command := exec.CommandContext(
		ctx,
		"go",
		"build",
		"-trimpath",
		"-buildvcs=false",
		"-o",
		serverPath,
		"./internal/guest/dockerproxy/testdata/httpserver",
	)
	command.Dir = repository

	command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)

	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build tiny HTTP server: %v\n%s", err, output)
	}

	dockerfile := []byte("FROM scratch\nCOPY server /server\nENTRYPOINT [\"/server\"]\n")
	if err := os.WriteFile(filepath.Join(buildDir, "Dockerfile"), dockerfile, 0o600); err != nil {
		t.Fatal(err)
	}

	return portTestArtifacts{
		buildDir: buildDir,
		rootFS:   createRootFSTar(t, serverPath),
	}
}

func importPortTestImage(docker testDockerCommand, rootFS []byte) {
	docker.t.Helper()

	docker.run(
		bytes.NewReader(rootFS),
		"image",
		"import",
		"--change",
		"EXPOSE 80",
		"--change",
		`ENTRYPOINT ["/server"]`,
		"-",
		"sbxr-port-test:vm",
	)
}

func testStreamedDockerWorkflows(
	t *testing.T,
	docker testDockerCommand,
	buildDir string,
	mappedSocket string,
) {
	t.Helper()

	const (
		imageName     = "sbxr-port-stream:vm"
		containerName = "sbxr-port-stream-vm"
	)

	// BuildKit cancels auxiliary streams when the build completes. Only attach needs the half-close relay.
	attach := docker
	docker.socket = mappedSocket

	docker.run(nil, "build", "--network=none", "--tag", imageName, buildDir)
	defer func() { _ = docker.tryRun("image", "rm", "--force", imageName) }()

	docker.run(
		nil,
		"run",
		"--detach",
		"--interactive",
		"--name",
		containerName,
		"--network=none",
		imageName,
		"stream",
	)
	defer func() { _ = docker.tryRun("rm", "--force", containerName) }()

	docker.run(nil, "exec", containerName, "/server", "mark")
	docker.run(nil, "exec", containerName, "/server", "check")

	output := attach.run(
		strings.NewReader("payload\n"),
		"attach",
		"--sig-proxy=false",
		containerName,
	)
	if !strings.Contains(output, "SBXR_GUESTPROXY_ATTACH:payload") {
		t.Fatalf("docker attach output = %q, want attach marker", output)
	}

	docker.run(nil, "rm", containerName)
}

func (docker testDockerCommand) run(stdin io.Reader, arguments ...string) string {
	docker.t.Helper()

	ctx, cancel := context.WithTimeout(docker.t.Context(), vmCommandTimeout)
	defer cancel()

	output, err := docker.execute(ctx, stdin, arguments...)
	if err != nil {
		docker.t.Fatalf("docker %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}

	return string(output)
}

func (docker testDockerCommand) tryRun(arguments ...string) error {
	ctx, cancel := context.WithTimeout(docker.t.Context(), 30*time.Second)
	defer cancel()

	_, err := docker.execute(ctx, nil, arguments...)

	return err
}

func (docker testDockerCommand) execute(
	ctx context.Context,
	stdin io.Reader,
	arguments ...string,
) ([]byte, error) {
	fullArguments := append([]string{"--host", "unix://" + docker.socket}, arguments...)
	command := exec.CommandContext(ctx, docker.path, fullArguments...)

	command.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	command.Stdin = stdin

	output, err := command.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("run Docker CLI: %w", err)
	}

	return output, nil
}

func createRootFSTar(t *testing.T, serverPath string) []byte {
	t.Helper()

	server, err := os.Open(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()

	info, err := server.Stat()
	if err != nil {
		t.Fatal(err)
	}

	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		t.Fatal(err)
	}

	header.Name = "server"
	header.Mode = 0o755

	var rootFS bytes.Buffer

	archive := tar.NewWriter(&rootFS)
	if err := archive.WriteHeader(header); err != nil {
		t.Fatal(err)
	}

	if _, err := io.Copy(archive, server); err != nil {
		t.Fatal(err)
	}

	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	return rootFS.Bytes()
}

func startTestDockerRelay(t *testing.T, socketPath, target string) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	relay := &testDockerRelay{
		listener: listener,
		target:   target,
		cancel:   cancel,
		done:     make(chan error, 1),
	}

	go func() {
		relay.done <- relay.serve(ctx)
	}()

	t.Cleanup(func() {
		relay.cancel()
		_ = relay.listener.Close()

		if err := <-relay.done; err != nil {
			t.Errorf("Docker test relay %s: %v", filepath.Base(socketPath), err)
		}
	})
}

func assertDockerHalfClose(t *testing.T, socketPath string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var dialer net.Dialer

	connection, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		if err := connection.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := io.WriteString(
		connection,
		"GET /_ping HTTP/1.1\r\nHost: docker\r\nConnection: close\r\n\r\n",
	); err != nil {
		t.Fatal(err)
	}

	writer, ok := connection.(interface{ CloseWrite() error })
	if !ok {
		t.Fatal("Docker test relay connection does not support CloseWrite")
	}

	if err := writer.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(connection)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(response, []byte("\r\n\r\nOK")) {
		t.Fatalf("Docker ping response after client CloseWrite = %q, want OK", response)
	}
}

func (relay *testDockerRelay) serve(ctx context.Context) error {
	var connections sync.WaitGroup

	var (
		errorsMu sync.Mutex
		serveErr error
	)

	stopClose := context.AfterFunc(ctx, func() {
		_ = relay.listener.Close()
	})
	defer stopClose()

	for {
		client, err := relay.listener.Accept()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				errorsMu.Lock()
				serveErr = errors.Join(serveErr, fmt.Errorf("accept Docker test connection: %w", err))
				errorsMu.Unlock()
			}

			break
		}

		connections.Go(func() {
			if err := relay.serveConnection(ctx, client); err != nil && ctx.Err() == nil {
				errorsMu.Lock()
				serveErr = errors.Join(serveErr, err)
				errorsMu.Unlock()
			}
		})
	}

	connections.Wait()

	return serveErr
}

func (relay *testDockerRelay) serveConnection(ctx context.Context, client net.Conn) error {
	defer func() { _ = client.Close() }()

	var dialer net.Dialer

	backend, err := dialer.DialContext(ctx, "unix", relay.target)
	if err != nil {
		return fmt.Errorf("dial mapped Docker socket: %w", err)
	}
	defer func() { _ = backend.Close() }()

	stopClose := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = backend.Close()
	})
	defer stopClose()

	return relayTestDockerConnections(client, backend)
}

func relayTestDockerConnections(client, backend net.Conn) error {
	results := make(chan testRelayResult, 2)

	// Do not forward client CloseWrite: libkrun resets the mapped guest stream instead of half-closing it.
	go copyTestDockerStream(results, "client to mapped socket", backend, client, false)
	go copyTestDockerStream(results, "mapped socket to client", client, backend, true)

	first := <-results
	if first.requestReadReset {
		// The response may already be delivered. Do not close the backend before observing its EOF.
		select {
		case response := <-results:
			return response.err
		case <-time.After(5 * time.Second):
			first.err = fmt.Errorf("response did not finish after request reset: %w", first.err)
		}
	}

	if first.err != nil {
		_ = client.Close()
		_ = backend.Close()
	}

	second := <-results
	if first.err == nil && second.requestReadReset {
		return nil
	}

	return errors.Join(first.err, second.err)
}

func copyTestDockerStream(
	results chan<- testRelayResult,
	direction string,
	destination net.Conn,
	source net.Conn,
	closeDestinationWrite bool,
) {
	var reader io.Reader = source
	if !closeDestinationWrite {
		reader = testRelayRequestReader{source}
	}

	_, copyErr := io.Copy(destination, reader)

	var err error
	// A peer close is harmless at final CloseWrite, never while copying response bytes.
	if copyErr != nil {
		err = fmt.Errorf("relay %s: %w", direction, copyErr)
	}

	if closeDestinationWrite && copyErr == nil {
		closeErr := closeTestDockerWrite(destination)
		if closeErr != nil &&
			!errors.Is(closeErr, net.ErrClosed) &&
			!errors.Is(closeErr, syscall.ENOTCONN) &&
			!errors.Is(closeErr, syscall.ECONNRESET) &&
			!errors.Is(closeErr, syscall.EPIPE) {
			err = errors.Join(err, fmt.Errorf("half-close %s: %w", direction, closeErr))
		}
	}

	results <- testRelayResult{err: err, requestReadReset: errors.Is(copyErr, errTestRelayRequestReset)}
}

var errTestRelayRequestReset = errors.New("client reset while reading request")

type testRelayRequestReader struct{ io.Reader }

func (r testRelayRequestReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if errors.Is(err, syscall.ECONNRESET) {
		return n, errors.Join(errTestRelayRequestReset, err)
	}

	return n, err //nolint:wrapcheck // Preserve the copy source's read result, including io.EOF.
}

func closeTestDockerWrite(conn net.Conn) error {
	writer, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		return errors.New("Docker test connection does not support CloseWrite")
	}

	if err := writer.CloseWrite(); err != nil {
		return fmt.Errorf("close Docker test write side: %w", err)
	}

	return nil
}

func shortVMDirectory(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "sbxr-gp-") //nolint:usetesting // t.TempDir can exceed the macOS unix socket limit.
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

func requiredVMPath(t *testing.T, name string) string {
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

func requiredExecutable(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("find required executable %s: %v", name, err)
	}

	return path
}

func vmKernelFormat() int {
	if runtime.GOARCH == "arm64" {
		return 0
	}

	return 1
}

func markerValue(t *testing.T, output, marker string) string {
	t.Helper()

	index := strings.LastIndex(output, marker)
	if index < 0 {
		t.Fatalf("guest shell output lacks %q:\n%s", marker, output)
	}

	value := output[index+len(marker):]
	if end := strings.IndexByte(value, '\n'); end >= 0 {
		value = value[:end]
	}

	return strings.TrimSpace(value)
}

func assertLoopbackPortReleased(t *testing.T, port uint16) {
	t.Helper()

	address := net.JoinHostPort("127.0.0.1", strconv.FormatUint(uint64(port), 10))

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", address)
	if err != nil {
		t.Fatalf("published port %d remains bound after docker rm: %v", port, err)
	}

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
}

func readVMConsole(path string) string {
	console, err := os.ReadFile(path)
	if err != nil {
		return "read console: " + err.Error()
	}

	return string(console)
}

type hostAPIFrame struct {
	method      guestapi.Method
	requestID   string
	containerID string
	ports       []guestapi.PortRequest
	hostPort    uint16
}

type hostAPILifecycle struct {
	hostPort uint16
}

type testAdmission struct {
	listener net.Listener
	hostPort uint16
}

type testHostAPI struct {
	listener net.Listener
	cancel   context.CancelFunc
	done     chan error
	frames   chan hostAPIFrame
	failures chan error

	mu         sync.Mutex
	pending    map[string]testAdmission
	containers map[string]testAdmission
}

func newTestHostAPI(t *testing.T, socketPath string) *testHostAPI {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	return &testHostAPI{
		listener:   listener,
		cancel:     nil,
		done:       make(chan error, 1),
		frames:     make(chan hostAPIFrame, 256),
		failures:   make(chan error, 8),
		mu:         sync.Mutex{},
		pending:    make(map[string]testAdmission),
		containers: make(map[string]testAdmission),
	}
}

func (server *testHostAPI) start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	server.cancel = cancel

	go func() {
		server.done <- server.serve(ctx)
	}()
}

func (server *testHostAPI) serve(ctx context.Context) error {
	var connections sync.WaitGroup

	stopClose := context.AfterFunc(ctx, func() {
		_ = server.listener.Close()
	})
	defer func() {
		stopClose()
		connections.Wait()
		server.closeAdmissions()
	}()

	for {
		conn, err := server.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}

			return fmt.Errorf("accept guest host API connection: %w", err)
		}

		connections.Go(func() {
			defer func() { _ = conn.Close() }()

			if err := server.serveConn(ctx, conn); err != nil {
				select {
				case server.failures <- err:
				case <-ctx.Done():
				}
			}
		})
	}
}

func (server *testHostAPI) serveConn(ctx context.Context, conn net.Conn) error {
	stopClose := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopClose()

	var request guestapi.Request
	if err := guestapi.ReadFrame(conn, &request); err != nil {
		return fmt.Errorf("read guest host API request: %w", err)
	}

	result, err := server.dispatch(ctx, request)
	if err != nil {
		if writeErr := guestapi.WriteFrame(conn, guestapi.Response{
			ID: request.ID,
			Error: &guestapi.ResponseError{
				Code:    "policy_denied",
				Message: err.Error(),
			},
		}); writeErr != nil {
			return fmt.Errorf("write guest host API error response: %w", writeErr)
		}

		return nil
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("marshal guest host API response: %w", err)
	}

	if err := guestapi.WriteFrame(conn, guestapi.Response{
		ID:     request.ID,
		Result: jsontext.Value(encoded),
	}); err != nil {
		return fmt.Errorf("write guest host API response: %w", err)
	}

	return nil
}

func (server *testHostAPI) dispatch(ctx context.Context, request guestapi.Request) (any, error) {
	switch request.Method {
	case guestapi.MethodPortsAdmit:
		var params guestapi.PortsAdmitRequest
		if err := json.Unmarshal(request.Params, &params, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("decode Ports.Admit: %w", err)
		}

		return server.admit(ctx, params)
	case guestapi.MethodPortsCommit:
		var params guestapi.PortsCommitRequest
		if err := json.Unmarshal(request.Params, &params, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("decode Ports.Commit: %w", err)
		}

		return guestapi.PortsCommitResponse{}, server.commit(params)
	case guestapi.MethodPortsAbort:
		var params guestapi.PortsAbortRequest
		if err := json.Unmarshal(request.Params, &params, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("decode Ports.Abort: %w", err)
		}

		server.abort(params)

		return guestapi.PortsAbortResponse{}, nil
	case guestapi.MethodPortsRelease:
		var params guestapi.PortsReleaseRequest
		if err := json.Unmarshal(request.Params, &params, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("decode Ports.Release: %w", err)
		}

		server.release(params)

		return guestapi.PortsReleaseResponse{}, nil
	case guestapi.MethodTrustSnapshot:
		return guestapi.TrustSnapshot{
			Generation: 1,
			CAPEM:      roots.PEM(),
			Inject:     false,
		}, nil
	case guestapi.MethodPing,
		guestapi.MethodInfo,
		guestapi.MethodShutdown,
		guestapi.MethodTrustUpdate,
		guestapi.MethodTrustReport:
		return nil, fmt.Errorf("unexpected agent method %q", request.Method)
	default:
		return nil, fmt.Errorf("unknown method %q", request.Method)
	}
}

func (server *testHostAPI) admit(
	ctx context.Context,
	request guestapi.PortsAdmitRequest,
) (guestapi.PortsAdmitResponse, error) {
	if request.RequestID == "" {
		return guestapi.PortsAdmitResponse{}, errors.New("empty admission request ID")
	}

	if len(request.Ports) != 1 {
		return guestapi.PortsAdmitResponse{}, fmt.Errorf("got %d ports, want one", len(request.Ports))
	}

	port := request.Ports[0]
	if port.Protocol != guestapi.PortProtocolTCP ||
		port.ContainerPort != 80 ||
		port.RequestedHostPort != 0 {
		return guestapi.PortsAdmitResponse{}, fmt.Errorf("unexpected port request: %#v", port)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return guestapi.PortsAdmitResponse{}, fmt.Errorf("bind admitted loopback port: %w", err)
	}

	address, err := net.ResolveTCPAddr("tcp4", listener.Addr().String())
	if err != nil {
		_ = listener.Close()

		return guestapi.PortsAdmitResponse{}, fmt.Errorf("read admitted loopback port: %w", err)
	}

	hostPort := uint16(address.Port) // #nosec G115 -- The kernel returned a valid TCP port.

	server.mu.Lock()
	if _, exists := server.pending[request.RequestID]; exists {
		server.mu.Unlock()

		_ = listener.Close()

		return guestapi.PortsAdmitResponse{}, errors.New("duplicate admission request ID")
	}

	server.pending[request.RequestID] = testAdmission{listener: listener, hostPort: hostPort}
	server.mu.Unlock()

	server.frames <- hostAPIFrame{
		method:      guestapi.MethodPortsAdmit,
		requestID:   request.RequestID,
		containerID: "",
		ports:       request.Ports,
		hostPort:    hostPort,
	}

	return guestapi.PortsAdmitResponse{
		Ports: []guestapi.AdmittedPort{{
			Protocol:      port.Protocol,
			ContainerPort: port.ContainerPort,
			HostPort:      hostPort,
		}},
	}, nil
}

func (server *testHostAPI) commit(request guestapi.PortsCommitRequest) error {
	if request.ContainerID == "" {
		return errors.New("empty committed container ID")
	}

	server.mu.Lock()

	admission, ok := server.pending[request.RequestID]
	if ok {
		delete(server.pending, request.RequestID)
		server.containers[request.ContainerID] = admission
	}
	server.mu.Unlock()

	if !ok {
		return fmt.Errorf("unknown admission request %q", request.RequestID)
	}

	server.frames <- hostAPIFrame{
		method:      guestapi.MethodPortsCommit,
		requestID:   request.RequestID,
		containerID: request.ContainerID,
		ports:       nil,
		hostPort:    admission.hostPort,
	}

	return nil
}

func (server *testHostAPI) abort(request guestapi.PortsAbortRequest) {
	server.mu.Lock()
	admission, ok := server.pending[request.RequestID]
	delete(server.pending, request.RequestID)
	server.mu.Unlock()

	if ok {
		_ = admission.listener.Close()
	}

	server.frames <- hostAPIFrame{
		method:      guestapi.MethodPortsAbort,
		requestID:   request.RequestID,
		containerID: "",
		ports:       nil,
		hostPort:    admission.hostPort,
	}
}

func (server *testHostAPI) release(request guestapi.PortsReleaseRequest) {
	server.mu.Lock()
	admission, ok := server.containers[request.ContainerID]
	delete(server.containers, request.ContainerID)
	server.mu.Unlock()

	if ok {
		_ = admission.listener.Close()
	}

	server.frames <- hostAPIFrame{
		method:      guestapi.MethodPortsRelease,
		requestID:   "",
		containerID: request.ContainerID,
		ports:       nil,
		hostPort:    admission.hostPort,
	}
}

func (server *testHostAPI) waitLifecycle(
	t *testing.T,
	containerID string,
) hostAPILifecycle {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	var admitted hostAPIFrame

	var committed bool

	for {
		select {
		case frame := <-server.frames:
			switch frame.method {
			case guestapi.MethodPortsAdmit:
				admitted = frame
				if len(frame.ports) != 1 ||
					frame.ports[0].Protocol != guestapi.PortProtocolTCP ||
					frame.ports[0].ContainerPort != 80 ||
					frame.ports[0].RequestedHostPort != 0 {
					t.Fatalf("unexpected Ports.Admit frame: %#v", frame)
				}
			case guestapi.MethodPortsCommit:
				if admitted.requestID == "" || frame.requestID != admitted.requestID {
					t.Fatalf("Ports.Commit request ID = %q, want %q", frame.requestID, admitted.requestID)
				}

				if frame.containerID != containerID {
					t.Fatalf("Ports.Commit container ID = %q, want %q", frame.containerID, containerID)
				}

				committed = true
			case guestapi.MethodPortsRelease:
				if frame.containerID != containerID {
					continue
				}

				if !committed {
					t.Fatal("Ports.Release arrived before Ports.Commit")
				}

				return hostAPILifecycle{hostPort: admitted.hostPort}
			case guestapi.MethodPortsAbort:
				t.Fatalf("unexpected Ports.Abort frame: %#v", frame)
			case guestapi.MethodPing,
				guestapi.MethodInfo,
				guestapi.MethodShutdown,
				guestapi.MethodTrustSnapshot,
				guestapi.MethodTrustUpdate,
				guestapi.MethodTrustReport:
				t.Fatalf("unexpected agent frame: %#v", frame)
			default:
				t.Fatalf("unknown frame: %#v", frame)
			}
		case err := <-server.failures:
			t.Fatalf("host API server: %v", err)
		case <-ctx.Done():
			t.Fatalf("wait for port lifecycle: %v", ctx.Err())
		}
	}
}

func (server *testHostAPI) stop() {
	server.cancel()
}

func (server *testHostAPI) wait() error {
	return <-server.done
}

func (server *testHostAPI) closeAdmissions() {
	server.mu.Lock()
	defer server.mu.Unlock()

	for requestID, admission := range server.pending {
		_ = admission.listener.Close()

		delete(server.pending, requestID)
	}

	for containerID, admission := range server.containers {
		_ = admission.listener.Close()

		delete(server.containers, containerID)
	}
}
