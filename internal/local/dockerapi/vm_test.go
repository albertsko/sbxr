//go:build vm

package dockerapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/hostapi"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/dockerctx"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	vmBootTimeout    = 8 * time.Minute
	vmCommandTimeout = 8 * time.Minute
	vmDataInit       = "sbxr.data_init=blank"
	vmImageName      = "sbxr-dockerapi-vm:gate"
	vmRunName        = "sbxr-dockerapi-vm-run"
	vmLogsName       = "sbxr-dockerapi-vm-logs"
	vmContainerName  = "sbxr-dockerapi-vm-test"
	vmDisconnectName = "sbxr-dockerapi-vm-disconnect"
	vmContextName    = "sbxr-dockerapi-vm"
)

//nolint:paralleltest // One VM test owns the host virtualization resources.
func TestDockerEndpointRealVM(
	t *testing.T,
) {
	environment := loadVMEnvironment(t)
	workDir := shortVMWorkDir(t)
	vm := startDockerVM(t, environment, workDir)
	waitForDockerGuest(t, vm)
	waitForDockerProxy(t, vm)

	probeCtx, probeCancel := context.WithTimeout(t.Context(), 2*time.Second)
	probeErr := probeDockerHalfClose(probeCtx, vm.dockerSocket)

	probeCancel()

	if probeErr != nil {
		t.Logf("libkrun host SHUT_WR reset the guest stream: %v", probeErr)
	} else {
		t.Log("libkrun host SHUT_WR preserved the guest read stream")
	}

	endpointPath := filepath.Join(workDir, "physical", "docker.sock")
	targetPath := vm.dockerSocket

	endpoint, err := New(Options{
		SocketPath: endpointPath,
		Reserve: reserveDial(func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer

			conn, err := dialer.DialContext(ctx, unixNetwork, targetPath)
			if err != nil {
				return nil, fmt.Errorf("dial guest Docker endpoint: %w", err)
			}

			return GuestStream(conn), nil
		}),
		Logger: testLogger(t),
	})
	if err != nil {
		t.Fatal(err)
	}

	serveEndpoint(t, endpoint)

	configDir := filepath.Join(workDir, "docker-config")

	contextOptions := dockerctx.Options{
		DockerConfigDir: configDir,
		Name:            vmContextName,
		Host:            "unix://" + endpointPath,
	}
	if err := dockerctx.Create(t.Context(), contextOptions); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := dockerctx.Remove(context.Background(), contextOptions); err != nil {
			t.Errorf("remove Docker context: %v", err)
		}
	})

	docker := dockerCommand{
		t:         t,
		path:      requiredExecutable(t, "docker"),
		configDir: configDir,
		context:   vmContextName,
	}

	info := docker.run(nil, "info", "--format", "{{.ServerVersion}}")
	if strings.TrimSpace(info) == "" {
		t.Fatal("docker info returned an empty server version")
	}

	buildDir := filepath.Join(workDir, "build")
	buildWorkload(t, buildDir)
	docker.run(nil, "build", "--network=none", "--tag", vmImageName, buildDir)
	t.Cleanup(func() {
		_ = docker.tryRun("image", "rm", "--force", vmImageName)
	})

	runOutput := docker.run(nil, "run", "--name", vmRunName, "--network=none", vmImageName, "oneshot")

	t.Cleanup(func() {
		_ = docker.tryRun("rm", "--force", vmRunName)
	})

	if strings.TrimSpace(runOutput) == "" {
		runOutput = docker.run(nil, "logs", vmRunName)
	}

	if strings.TrimSpace(runOutput) != "SBXR_DOCKERAPI_RUN_OK" {
		t.Fatalf("docker run output = %q, want SBXR_DOCKERAPI_RUN_OK", runOutput)
	}

	docker.run(nil, "rm", vmRunName)

	docker.run(
		nil,
		"run",
		"--detach",
		"--interactive",
		"--name",
		vmContainerName,
		"--network=none",
		vmImageName,
		"stream",
	)
	t.Cleanup(func() {
		_ = docker.tryRun("rm", "--force", vmContainerName)
	})

	docker.run(nil, "exec", vmContainerName, "/workload", "mark")
	docker.run(nil, "exec", vmContainerName, "/workload", "check")

	docker.run(nil, "run", "--detach", "--name", vmLogsName, "--network=none", vmImageName, "logs")
	t.Cleanup(func() {
		_ = docker.tryRun("rm", "--force", vmLogsName)
	})

	logOutput := docker.run(nil, "logs", "--follow", vmLogsName)
	if !strings.Contains(logOutput, "SBXR_DOCKERAPI_STREAM_READY") ||
		!strings.Contains(logOutput, "SBXR_DOCKERAPI_LOGS_FOLLOW") {
		t.Fatalf("docker logs --follow output = %q, want both log markers", logOutput)
	}

	docker.run(nil, "rm", vmLogsName)

	// A detached -i container has StdinOnce=false: dockerd detaches on client EOF.
	// Keep the writer open until the one-line workload exits and its output reaches the CLI.
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()

	if _, err := io.WriteString(writer, "payload\n"); err != nil {
		t.Fatal(err)
	}

	attachOutput := docker.run(input, "attach", "--sig-proxy=false", vmContainerName)
	if !strings.Contains(attachOutput, "SBXR_DOCKERAPI_ATTACH:payload") {
		t.Fatalf("docker attach output = %q, want attach marker", attachOutput)
	}

	docker.run(nil, "rm", vmContainerName)

	docker.run(
		nil,
		"run",
		"--detach",
		"--interactive",
		"--name",
		vmDisconnectName,
		"--network=none",
		vmImageName,
		"stream",
	)
	t.Cleanup(func() {
		_ = docker.tryRun("rm", "--force", vmDisconnectName)
	})

	testDisconnectedDockerStreams(t, endpointPath, endpoint, vm, vmDisconnectName)
	docker.run(nil, "rm", "--force", vmDisconnectName)

	waitForActiveConnections(t, endpoint, 0)
}

func testDisconnectedDockerStreams(
	t *testing.T,
	socketPath string,
	endpoint *Endpoint,
	vm *dockerVM,
	containerName string,
) {
	t.Helper()

	waitForActiveConnections(t, endpoint, 0)
	baseline := guestProxyProcessUsage(t, vm)

	streams := []struct {
		name     string
		request  string
		status   int
		readBody bool
	}{
		{
			name: "logs follow",
			request: "GET /containers/" + containerName +
				"/logs?follow=1&stdout=1&stderr=1 HTTP/1.1\r\nHost: docker\r\n\r\n",
			status:   http.StatusOK,
			readBody: true,
		},
		{
			name:     "events",
			request:  "GET /events HTTP/1.1\r\nHost: docker\r\n\r\n",
			status:   http.StatusOK,
			readBody: false,
		},
		{
			name: "attach",
			request: "POST /containers/" + containerName +
				"/attach?logs=0&stream=1&stdin=1&stdout=1&stderr=1 HTTP/1.1\r\n" +
				"Host: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n",
			status:   http.StatusSwitchingProtocols,
			readBody: false,
		},
	}

	for _, stream := range streams {
		t.Run(stream.name, func(t *testing.T) {
			disconnectDockerStream(t, socketPath, stream.request, stream.status, stream.readBody)
			waitForActiveConnections(t, endpoint, 0)
			waitGuestProxyUsage(t, vm, baseline)
		})
	}
}

type proxyProcessUsage struct {
	fileDescriptors int
	threads         int
}

func guestProxyProcessUsage(t *testing.T, vm *dockerVM) proxyProcessUsage {
	t.Helper()

	output := runGuestCommand(t, vm, `
set -eu
pid=$(systemctl show --property=MainPID --value sbxr-docker-proxy.service)
test "$pid" -gt 1
printf 'SBXR_PROXY_FDS=%s\n' "$(find "/proc/$pid/fd" -mindepth 1 -maxdepth 1 | wc -l)"
printf 'SBXR_PROXY_THREADS=%s\n' "$(find "/proc/$pid/task" -mindepth 1 -maxdepth 1 | wc -l)"
`)

	fileDescriptors, err := strconv.Atoi(markerValue(t, output, "SBXR_PROXY_FDS="))
	if err != nil {
		t.Fatal(err)
	}

	threads, err := strconv.Atoi(markerValue(t, output, "SBXR_PROXY_THREADS="))
	if err != nil {
		t.Fatal(err)
	}

	return proxyProcessUsage{fileDescriptors: fileDescriptors, threads: threads}
}

func disconnectDockerStream(
	t *testing.T,
	socketPath, request string,
	wantStatus int,
	readBody bool,
) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	connection, err := (&net.Dialer{}).DialContext(ctx, unixNetwork, socketPath)
	if err != nil {
		t.Fatal(err)
	}

	if deadline, ok := ctx.Deadline(); ok {
		if err := connection.SetDeadline(deadline); err != nil {
			_ = connection.Close()

			t.Fatal(err)
		}
	}

	if _, err := io.WriteString(connection, request); err != nil {
		_ = connection.Close()

		t.Fatal(err)
	}

	response, err := http.ReadResponse(bufio.NewReader(connection), nil)
	if err != nil {
		_ = connection.Close()

		t.Fatal(err)
	}

	if response.StatusCode != wantStatus {
		_ = response.Body.Close()
		_ = connection.Close()

		t.Fatalf("Docker stream status = %d, want %d", response.StatusCode, wantStatus)
	}

	if readBody {
		var first [1]byte
		if _, err := io.ReadFull(response.Body, first[:]); err != nil {
			_ = response.Body.Close()
			_ = connection.Close()

			t.Fatal(err)
		}
	}

	_ = connection.Close()
	_ = response.Body.Close()
}

func waitGuestProxyUsage(
	t *testing.T,
	vm *dockerVM,
	baseline proxyProcessUsage,
) {
	t.Helper()

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		current := guestProxyProcessUsage(t, vm)
		if current.fileDescriptors <= baseline.fileDescriptors &&
			current.threads <= baseline.threads+1 {
			return
		}

		select {
		case <-timer.C:
			t.Fatalf("guest proxy usage = %+v, want no growth beyond %+v", current, baseline)
		case <-ticker.C:
		}
	}
}

func markerValue(t *testing.T, output, marker string) string {
	t.Helper()

	for line := range strings.Lines(output) {
		if _, value, ok := strings.Cut(line, marker); ok {
			return strings.TrimSpace(value)
		}
	}

	t.Fatalf("guest output lacks marker %q:\n%s", marker, output)

	return ""
}

type vmEnvironment struct {
	vmBinary    string
	imageDir    string
	libDir      string
	artifactDir string
}

type vmProcessResult struct {
	output []byte
	err    error
}

type dockerVM struct {
	t            *testing.T
	client       *guestclient.Client
	dockerSocket string
	command      *exec.Cmd
	done         chan vmProcessResult
	consolePath  string
	finished     bool
}

type dockerVMHostPublisher struct{}

func (dockerVMHostPublisher) Admit(
	context.Context,
	string,
	[]guestapi.PortRequest,
) ([]guestapi.AdmittedPort, error) {
	return nil, nil
}

func (dockerVMHostPublisher) Commit(string, string) error {
	return nil
}

func (dockerVMHostPublisher) Abort(string) {}

func (dockerVMHostPublisher) Release(string) {}

func (dockerVMHostPublisher) Reconcile([]string) {}

type dockerCommand struct {
	t         *testing.T
	path      string
	configDir string
	context   string
}

func loadVMEnvironment(t *testing.T) vmEnvironment {
	t.Helper()

	environment := vmEnvironment{
		vmBinary:    requiredVMPath(t, "SBXR_VM_BINARY"),
		imageDir:    requiredVMPath(t, "SBXR_IMAGE_DIR"),
		libDir:      requiredVMPath(t, "SBXR_LIB_DIR"),
		artifactDir: requiredVMPath(t, "SBXR_VM_ARTIFACT_DIR"),
	}

	if err := os.MkdirAll(environment.artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}

	return environment
}

func startDockerVM(t *testing.T, environment vmEnvironment, workDir string) *dockerVM {
	t.Helper()

	runDir := filepath.Join(workDir, "vm")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	dataPath := filepath.Join(workDir, "data.ext4")
	createVMDataDisk(t, dataPath)

	consolePath := filepath.Join(environment.artifactDir, "dockerapi-serial.log")
	agentSocket := filepath.Join(runDir, guestapi.AgentSocketName)
	dockerSocket := filepath.Join(runDir, guestapi.DockerSocketName)
	hostSocket := filepath.Join(runDir, guestapi.HostSocketName)

	hostServer, err := hostapi.New(hostapi.Options{
		SocketPath: hostSocket,
		Publisher:  dockerVMHostPublisher{},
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

	hostDone := make(chan error, 1)

	go func() {
		hostDone <- hostServer.Serve(t.Context())
	}()

	t.Cleanup(func() {
		if err := hostServer.Close(); err != nil {
			t.Errorf("close Docker VM host API: %v", err)
		}

		if err := <-hostDone; err != nil {
			t.Errorf("serve Docker VM host API: %v", err)
		}
	})

	config := vmm.Config{
		LibDir:       environment.libDir,
		Kernel:       filepath.Join(environment.imageDir, "kernel"),
		KernelFormat: vmKernelFormat(),
		Initramfs:    filepath.Join(environment.imageDir, "initramfs.cpio"),
		Cmdline:      vmDataInit,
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

	configPath := filepath.Join(runDir, "config.json")
	if err := os.WriteFile(configPath, configData, 0o600); err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), environment.vmBinary, "__vm", configPath)

	var output bytes.Buffer

	command.Stdout = &output
	command.Stderr = &output

	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	vm := &dockerVM{
		t:            t,
		client:       guestclient.New(agentSocket),
		dockerSocket: dockerSocket,
		command:      command,
		done:         make(chan vmProcessResult, 1),
		consolePath:  consolePath,
		finished:     false,
	}

	go func() {
		err := command.Wait()
		vm.done <- vmProcessResult{output: append([]byte(nil), output.Bytes()...), err: err}
	}()

	t.Cleanup(func() {
		if vm.finished {
			return
		}

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := vm.client.Shutdown(shutdownCtx); err != nil {
			_ = command.Process.Kill()
		}

		select {
		case <-vm.done:
			vm.finished = true
		case <-shutdownCtx.Done():
			_ = command.Process.Kill()

			<-vm.done
			vm.finished = true
		}
	})

	return vm
}

func waitForDockerGuest(t *testing.T, vm *dockerVM) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), vmBootTimeout)
	defer cancel()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error

	for {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, time.Second)
		info, err := vm.client.Info(attemptCtx)

		attemptCancel()

		if err == nil && info.DockerReady {
			return
		}

		lastErr = err

		select {
		case result := <-vm.done:
			vm.finished = true
			t.Fatalf("VM exited before Docker readiness: %v; output: %s; console:\n%s",
				result.err, result.output, readVMConsole(t, vm))
		case <-ctx.Done():
			t.Fatalf("wait for guest Docker readiness: %v; last error: %v; console:\n%s",
				ctx.Err(), lastErr, readVMConsole(t, vm))
		case <-ticker.C:
		}
	}
}

func waitForDockerProxy(t *testing.T, vm *dockerVM) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error

	for {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		err := pingDockerSocket(attemptCtx, vm.dockerSocket)

		attemptCancel()

		if err == nil {
			return
		}

		lastErr = err

		select {
		case <-ctx.Done():
			t.Fatalf(
				"wait for production guest Docker proxy: %v; last error: %v; console:\n%s",
				ctx.Err(),
				lastErr,
				readVMConsole(t, vm),
			)
		case <-ticker.C:
		}
	}
}

func pingDockerSocket(ctx context.Context, socketPath string) error {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer

			return dialer.DialContext(ctx, unixNetwork, socketPath)
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{Transport: transport}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return fmt.Errorf("create Docker ping request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("send Docker ping request: %w", err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("read Docker ping response: %w", err)
	}

	if response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "OK" {
		return fmt.Errorf("Docker ping returned %d %q", response.StatusCode, body)
	}

	return nil
}

func probeDockerHalfClose(ctx context.Context, socketPath string) error {
	var dialer net.Dialer

	connection, err := dialer.DialContext(ctx, unixNetwork, socketPath)
	if err != nil {
		return fmt.Errorf("dial Docker socket: %w", err)
	}
	defer func() { _ = connection.Close() }()

	deadline, ok := ctx.Deadline()
	if ok {
		if err := connection.SetDeadline(deadline); err != nil {
			return fmt.Errorf("set Docker socket deadline: %w", err)
		}
	}

	if _, err := io.WriteString(
		connection,
		"GET /_ping HTTP/1.1\r\nHost: docker\r\nConnection: close\r\n\r\n",
	); err != nil {
		return fmt.Errorf("write Docker ping request: %w", err)
	}

	writer, ok := connection.(interface{ CloseWrite() error })
	if !ok {
		return errors.New("Docker socket does not support CloseWrite")
	}

	if err := writer.CloseWrite(); err != nil {
		return fmt.Errorf("half-close Docker socket: %w", err)
	}

	response, err := io.ReadAll(connection)
	if err != nil {
		return fmt.Errorf("read Docker ping response: %w", err)
	}

	if !bytes.Contains(response, []byte("\r\n\r\nOK")) {
		return fmt.Errorf("Docker ping response after SHUT_WR = %q", response)
	}

	return nil
}

func buildWorkload(t *testing.T, buildDir string) {
	t.Helper()

	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}

	workloadPath := filepath.Join(buildDir, "workload")
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", workloadPath,
		"./internal/local/dockerapi/testdata/workload")
	build.Dir = moduleRoot(t)

	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)

	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build Docker workload: %v; output:\n%s", err, output)
	}

	dockerfile := []byte("FROM scratch\nCOPY workload /workload\nENTRYPOINT [\"/workload\"]\n")
	if err := os.WriteFile(filepath.Join(buildDir, "Dockerfile"), dockerfile, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (docker dockerCommand) run(stdin io.Reader, arguments ...string) string {
	docker.t.Helper()

	ctx, cancel := context.WithTimeout(docker.t.Context(), vmCommandTimeout)
	defer cancel()

	output, err := docker.execute(ctx, stdin, arguments...)
	if err != nil {
		docker.t.Fatalf("docker %s: %v; output:\n%s", strings.Join(arguments, " "), err, output)
	}

	return string(output)
}

func (docker dockerCommand) tryRun(arguments ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := docker.execute(ctx, nil, arguments...)

	return err
}

func (docker dockerCommand) execute(ctx context.Context, stdin io.Reader, arguments ...string) ([]byte, error) {
	allArguments := append([]string{"--config", docker.configDir, "--context", docker.context}, arguments...)
	command := exec.CommandContext(ctx, docker.path, allArguments...)
	command.Stdin = stdin

	output, err := command.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("run Docker CLI: %w", err)
	}

	return output, nil
}

func runGuestCommand(t *testing.T, vm *dockerVM, command string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), vmCommandTimeout)
	defer cancel()

	shell, err := vm.client.OpenShell(ctx, guestapi.ShellResize{Rows: 40, Columns: 160})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shell.Close() }()

	const (
		markerPrefix = "__SBXR_DOCKERAPI_"
		beginMarker  = markerPrefix + "BEGIN__"
		statusMarker = markerPrefix + "STATUS__"
	)

	script := "stty -echo\nprintf '\\n%s%s\\n' " + shellQuote(markerPrefix) + " 'BEGIN__'\n/bin/bash -c " +
		shellQuote(command) + "\nstatus=$?\nprintf '\\n%s%s%d\\n' " + shellQuote(markerPrefix) +
		" 'STATUS__' \"$status\"\nread -r _; exit\n"
	if err := writeFull(shell, []byte(script)); err != nil {
		t.Fatal(err)
	}

	output, err := readGuestCommandOutput(shell, statusMarker)
	if err != nil {
		t.Fatal(err)
	}

	text := strings.ReplaceAll(output, "\r", "")

	statusAt := strings.LastIndex(text, statusMarker)
	if statusAt < 0 {
		t.Fatalf("guest shell output lacks status marker:\n%s", text)
	}

	begin := strings.LastIndex(text[:statusAt], beginMarker)
	if begin < 0 {
		t.Fatalf("guest shell output lacks begin marker:\n%s", text)
	}

	statusText := strings.TrimSpace(strings.SplitN(text[statusAt+len(statusMarker):], "\n", 2)[0])

	status, err := strconv.Atoi(statusText)
	if err != nil {
		t.Fatalf("parse guest command status %q: %v", statusText, err)
	}

	body := strings.TrimSpace(text[begin+len(beginMarker) : statusAt])
	if status != 0 {
		t.Fatalf("guest command exited %d; output:\n%s", status, body)
	}

	return body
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

func writeFull(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write guest shell: %w", err)
		}

		data = data[written:]
	}

	return nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func createVMDataDisk(t *testing.T, path string) {
	t.Helper()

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
		t.Fatalf("%s is required by the real-VM test: %v", name, err)
	}

	return path
}

func moduleRoot(t *testing.T) string {
	t.Helper()

	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	root, err := filepath.Abs(filepath.Join(workingDir, "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func shortVMWorkDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "sbxr-davm-") //nolint:usetesting // t.TempDir can exceed the macOS Unix socket limit.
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

func vmKernelFormat() int {
	if runtime.GOARCH == "arm64" {
		return 0
	}

	return 1
}

func readVMConsole(t *testing.T, vm *dockerVM) string {
	t.Helper()

	console, err := os.ReadFile(vm.consolePath)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}

	if err != nil {
		t.Fatalf("read VM console: %v", err)
	}

	return string(console)
}
