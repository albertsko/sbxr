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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	vmBootTimeout    = 8 * time.Minute
	vmCommandTimeout = 5 * time.Minute
)

func TestVMDockerPublishedPortLifecycle(t *testing.T) { //nolint:paralleltest // One VM test owns host virtualization resources.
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

	importPortTestImage(t, environment.repository, vm.dockerSocket, workDir)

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

	command := exec.Command(environment.binary, "__vm", configPath) //nolint:noctx // Cleanup terminates this VM process.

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
		t.Logf("forced VM stop: %v; sbxr output:\n%s\nconsole:\n%s", err, output.String(), readVMConsole(vm.consolePath))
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

func importPortTestImage(t *testing.T, repository, dockerSocket, workDir string) {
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

	rootFS := createRootFSTar(t, serverPath)
	query := url.Values{
		"changes": {"EXPOSE 80", `ENTRYPOINT ["/server"]`},
		"fromSrc": {"-"},
		"repo":    {"sbxr-port-test"},
		"tag":     {"vm"},
	}

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"http://docker/images/create?"+query.Encode(),
		bytes.NewReader(rootFS),
	)
	if err != nil {
		t.Fatal(err)
	}

	request.Header.Set("Content-Type", "application/x-tar")

	transport := new(http.Transport)
	transport.DisableCompression = true
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", dockerSocket)
	}
	t.Cleanup(transport.CloseIdleConnections)

	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("import scratch image through guest proxy: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	const maxImportResponse = 1 << 20

	body, err := io.ReadAll(io.LimitReader(response.Body, maxImportResponse+1))
	if err != nil {
		t.Fatal(err)
	}

	if len(body) > maxImportResponse {
		t.Fatal("Docker image import response exceeds 1 MiB")
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		t.Fatalf("Docker image import returned %s:\n%s", response.Status, body)
	}

	for line := range bytes.Lines(body) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}

		var message struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := json.Unmarshal(line, &message); err != nil {
			t.Fatalf("decode Docker image import response: %v\n%s", err, body)
		}

		if message.Error != "" || message.ErrorDetail.Message != "" {
			t.Fatalf("Docker image import failed: %s%s", message.Error, message.ErrorDetail.Message)
		}
	}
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
	case guestapi.MethodPing, guestapi.MethodInfo, guestapi.MethodShutdown:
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
			case guestapi.MethodPing, guestapi.MethodInfo, guestapi.MethodShutdown:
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
