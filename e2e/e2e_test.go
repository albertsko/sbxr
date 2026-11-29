package e2e

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	busyboxRepository   = "library/busybox"
	helloRepository     = "testcontainers/helloworld"
	ryukRepository      = "testcontainers/ryuk"
	disallowedHostPort  = 19080
	publishedPortTarget = "8080/tcp"
)

func TestE2E(t *testing.T) { //nolint:paralleltest // The real-VM suite owns process-wide state and deliberately runs serially.
	executedTest.Add(1)

	steps := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "initialize", run: testInitialize},
		{name: "golden_path", run: testGoldenPath},
		{name: "egress_golden_path", run: testEgressGoldenPath},
		{name: "egress_bypass_security", run: testEgressBypassSecurity},
		{name: "docker_workflows", run: testDockerWorkflows},
		{name: "port_policy", run: testPortPolicy},
		{name: "stopped_host_wakes", run: testStoppedHostWakes},
		{name: "remove_leaves_nothing", run: testRemoveLeavesNothing},
	}
	for _, step := range steps {
		if !t.Run(step.name, step.run) {
			t.FailNow()
		}
	}
}

func testInitialize(t *testing.T) {
	t.Helper()

	result := e2eSuite.cli(t, "init", "--yes", "--json")
	requireJSON(t, result.stdout)

	e2eSuite.initialized = true

	if err := e2eSuite.applySystemdUnitWrapper(t.Context()); err != nil {
		t.Fatal(err)
	}

	e2eSuite.writeHostConfig(t, e2eSuite.primaryHost)
	result = e2eSuite.cli(t, "host", "create", e2eSuite.primaryHost, "--yes", "--json")
	requireJSON(t, result.stdout)

	result = e2eSuite.cli(t, "host", "list", "--json")
	requireJSON(t, result.stdout)

	if !strings.Contains(result.stdout, e2eSuite.primaryHost) {
		t.Fatalf("host list does not contain %q: %s", e2eSuite.primaryHost, result.stdout)
	}

	result = e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)

	result = e2eSuite.cli(t, "host", "use", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)
}

func testGoldenPath(t *testing.T) {
	t.Helper()

	busybox := e2eSuite.images[busyboxRepository]

	result := e2eSuite.docker(t, e2eSuite.primaryHost, "run", "--rm", "--pull=always", busybox, "echo", "golden-ok")
	if strings.TrimSpace(result.stdout) != "golden-ok" {
		t.Fatalf("golden container output = %q, want golden-ok", strings.TrimSpace(result.stdout))
	}

	result = e2eSuite.cli(t, "env", e2eSuite.primaryHost)

	want := "export DOCKER_CONTEXT=sbxr-" + e2eSuite.primaryHost
	if strings.TrimSpace(result.stdout) != want {
		t.Fatalf("sbxr env output = %q, want %q", strings.TrimSpace(result.stdout), want)
	}

	result = e2eSuite.cli(t, "env", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)

	if !strings.Contains(result.stdout, "sbxr-"+e2eSuite.primaryHost) {
		t.Fatalf("JSON env output does not name context: %s", result.stdout)
	}

	result = e2eSuite.run(t, "docker", "context", "inspect", "sbxr-"+e2eSuite.primaryHost)
	if !strings.Contains(result.stdout, filepath.Join("hosts", e2eSuite.primaryHost, "docker.sock")) {
		t.Fatalf("Docker context has the wrong endpoint: %s", result.stdout)
	}
}

func testDockerWorkflows(t *testing.T) {
	t.Helper()

	workflows := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "run_exec_logs", run: testRunExecLogs},
		{name: "scratch_build", run: testScratchBuild},
		{name: "compose", run: testCompose},
		{name: "testcontainers", run: testTestcontainers},
	}
	for _, workflow := range workflows {
		if !t.Run(workflow.name, workflow.run) {
			t.FailNow()
		}
	}
}

func testRunExecLogs(t *testing.T) {
	t.Helper()

	const containerName = "sbxr-e2e-workflow"

	busybox := e2eSuite.images[busyboxRepository]
	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"run",
		"--detach",
		"--name",
		containerName,
		busybox,
		"sh",
		"-c",
		`echo run-ready; trap "exit 0" TERM INT; while :; do sleep 1; done`,
	)

	removed := false

	t.Cleanup(func() {
		if !removed {
			e2eSuite.dockerCleanup(t, e2eSuite.primaryHost, "rm", "--force", containerName)
		}
	})

	e2eSuite.docker(t, e2eSuite.primaryHost, "exec", containerName, "sh", "-c", "printf exec-ok >/tmp/result")

	result := e2eSuite.docker(t, e2eSuite.primaryHost, "exec", containerName, "cat", "/tmp/result")
	if result.stdout != "exec-ok" {
		t.Fatalf("docker exec output = %q, want exec-ok", result.stdout)
	}

	result = e2eSuite.docker(t, e2eSuite.primaryHost, "logs", containerName)
	if !strings.Contains(result.stdout, "run-ready") {
		t.Fatalf("docker logs output does not contain run-ready: %s", result.stdout)
	}

	e2eSuite.docker(t, e2eSuite.primaryHost, "rm", "--force", containerName)

	removed = true
}

func testScratchBuild(t *testing.T) {
	t.Helper()

	contextDirectory := t.TempDir()
	if err := os.WriteFile(filepath.Join(contextDirectory, "payload"), []byte("scratch-ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	dockerfile := "FROM scratch\nCOPY payload /payload\n"
	if err := os.WriteFile(filepath.Join(contextDirectory, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}

	tag := "sbxr-e2e-scratch:" + strconv.Itoa(os.Getpid())
	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"build",
		"--network=none",
		"--pull=false",
		"--tag",
		tag,
		contextDirectory,
	)

	removed := false

	t.Cleanup(func() {
		if !removed {
			e2eSuite.dockerCleanup(t, e2eSuite.primaryHost, "image", "rm", "--force", tag)
		}
	})

	result := e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"image",
		"inspect",
		"--format",
		"{{json .RootFS.Layers}}",
		tag,
	)
	requireJSON(t, result.stdout)

	e2eSuite.docker(t, e2eSuite.primaryHost, "image", "rm", "--force", tag)

	removed = true
}

func testCompose(t *testing.T) {
	t.Helper()

	projectDirectory := t.TempDir()
	compose := fmt.Sprintf(`services:
  web:
    image: %s
    command: ["sh", "-c", "mkdir -p /www && echo compose-ok >/www/index.html && exec httpd -f -p 8080 -h /www"]
    ports:
      - "127.0.0.1::8080"
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/"]
      interval: 1s
      timeout: 1s
      retries: 30
  helper:
    image: %s
    command: ["sh", "-c", "trap 'exit 0' TERM INT; while :; do sleep 1; done"]
`, e2eSuite.images[busyboxRepository], e2eSuite.images[busyboxRepository])

	composePath := filepath.Join(projectDirectory, "compose.yaml")
	if err := os.WriteFile(composePath, []byte(compose), 0o600); err != nil {
		t.Fatal(err)
	}

	project := "sbxr-e2e-" + strconv.Itoa(os.Getpid())
	down := false

	t.Cleanup(func() {
		if !down {
			e2eSuite.dockerCleanup(
				t,
				e2eSuite.primaryHost,
				"compose",
				"--project-name",
				project,
				"--file",
				composePath,
				"down",
				"--volumes",
			)
		}
	})

	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"compose",
		"--project-name",
		project,
		"--file",
		composePath,
		"up",
		"--detach",
		"--wait",
		"--wait-timeout",
		"60",
	)
	result := e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"compose",
		"--project-name",
		project,
		"--file",
		composePath,
		"ps",
		"--format",
		"json",
	)
	requireJSONStream(t, result.stdout)

	if !strings.Contains(result.stdout, "web") || !strings.Contains(result.stdout, "helper") {
		t.Fatalf("Compose did not start both services: %s", result.stdout)
	}

	result = e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"compose",
		"--project-name",
		project,
		"--file",
		composePath,
		"port",
		"web",
		"8080",
	)
	port := parsePublishedPort(t, result.stdout)
	requireHTTPBody(t, "http://127.0.0.1:"+port+"/", "compose-ok")

	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"compose",
		"--project-name",
		project,
		"--file",
		composePath,
		"down",
		"--volumes",
	)

	down = true
}

func testTestcontainers(t *testing.T) {
	t.Helper()

	for _, entry := range e2eSuite.env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			t.Setenv(key, value)
		}
	}

	result := e2eSuite.run(
		t,
		"docker",
		"context",
		"inspect",
		"--format",
		"{{.Endpoints.docker.Host}}",
		"sbxr-"+e2eSuite.primaryHost,
	)

	dockerHost := strings.TrimSpace(result.stdout)
	if !strings.HasPrefix(dockerHost, "unix://") {
		t.Fatalf("Docker context endpoint = %q, want unix socket", dockerHost)
	}

	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", dockerHost)
	t.Setenv("TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE", "/var/run/docker.sock")
	t.Setenv("TESTCONTAINERS_RYUK_DISABLED", "false")

	request := testcontainers.ContainerRequest{
		Image:           e2eSuite.images[helloRepository],
		ExposedPorts:    []string{publishedPortTarget},
		WaitingFor:      wait.ForHTTP("/").WithPort(publishedPortTarget).WithStartupTimeout(2 * time.Minute),
		AlwaysPullImage: true,
	}

	container, err := testcontainers.GenericContainer(t.Context(), testcontainers.GenericContainerRequest{
		ContainerRequest: request,
		Started:          true,
		Logger:           tclog.TestLogger(t),
	})
	if err != nil {
		t.Fatalf("start Testcontainers container: %v", err)
	}

	terminated := false

	t.Cleanup(func() {
		if !terminated {
			if err := testcontainers.TerminateContainer(container); err != nil {
				t.Errorf("terminate Testcontainers container: %v", err)
			}
		}
	})

	mappedPort, err := container.MappedPort(t.Context(), publishedPortTarget)
	if err != nil {
		t.Fatalf("resolve Testcontainers port: %v", err)
	}

	requireHTTPBody(t, "http://127.0.0.1:"+mappedPort.Port()+"/", "Hello world")

	result = e2eSuite.docker(t, e2eSuite.primaryHost, "ps", "--format", "{{.Image}}")

	ryukImage := strings.TrimPrefix(e2eSuite.images[ryukRepository], "docker.io/")
	if !strings.Contains(result.stdout, ryukImage) {
		t.Fatalf("Testcontainers Ryuk is not running: %s", result.stdout)
	}

	if err := testcontainers.TerminateContainer(container); err != nil {
		t.Fatalf("terminate Testcontainers container: %v", err)
	}

	terminated = true
}

func testPortPolicy(t *testing.T) {
	t.Helper()

	portTests := []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "physical_host_conflict", run: testPhysicalHostPortConflict},
		{name: "outside_allow", run: testPortOutsideAllow},
		{name: "wildcard_rewrite", run: testWildcardRewrite},
		{name: "two_hosts_conflict", run: testTwoHostPortConflict},
	}
	for _, portTest := range portTests {
		if !t.Run(portTest.name, portTest.run) {
			t.FailNow()
		}
	}
}

func testPhysicalHostPortConflict(t *testing.T) {
	t.Helper()

	listener, port := listenOnAllowedPort(t)
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close conflict listener: %v", err)
		}
	})

	result := e2eSuite.dockerFailure(
		t,
		e2eSuite.primaryHost,
		"create",
		"--name",
		"sbxr-e2e-host-conflict",
		"--publish",
		fmt.Sprintf("%d:8080", port),
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)
	if strings.TrimSpace(result.stderr+result.stdout) == "" {
		t.Fatal("host port conflict returned no Docker error")
	}

	requireHostRunning(t, e2eSuite.primaryHost)
}

func testPortOutsideAllow(t *testing.T) {
	t.Helper()

	result := e2eSuite.dockerFailure(
		t,
		e2eSuite.primaryHost,
		"create",
		"--name",
		"sbxr-e2e-policy-denied",
		"--publish",
		fmt.Sprintf("%d:8080", disallowedHostPort),
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)

	combined := strings.ToLower(result.stderr + result.stdout)
	if !strings.Contains(combined, "allow") && !strings.Contains(combined, "denied") && !strings.Contains(combined, "policy") {
		t.Fatalf("port policy error is not actionable: %s", combined)
	}

	requireHostRunning(t, e2eSuite.primaryHost)
}

func testWildcardRewrite(t *testing.T) {
	t.Helper()

	const containerName = "sbxr-e2e-wildcard"

	listener, selectedPort := listenOnAllowedPort(t)
	if err := listener.Close(); err != nil {
		t.Fatalf("release wildcard test port: %v", err)
	}

	result := e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"create",
		"--name",
		containerName,
		"--publish",
		fmt.Sprintf("0.0.0.0:%d:8080", selectedPort),
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)
	removed := false

	t.Cleanup(func() {
		if !removed {
			e2eSuite.dockerCleanup(t, e2eSuite.primaryHost, "rm", "--force", containerName)
		}
	})

	combined := strings.ToLower(result.stderr + result.stdout)
	if !strings.Contains(combined, "loopback") && !strings.Contains(combined, "127.0.0.1") {
		t.Fatalf("wildcard publish did not warn about loopback rewrite: %s", combined)
	}

	e2eSuite.docker(t, e2eSuite.primaryHost, "start", containerName)

	result = e2eSuite.docker(t, e2eSuite.primaryHost, "port", containerName, publishedPortTarget)

	port := parsePublishedPort(t, result.stdout)
	if port != strconv.Itoa(selectedPort) {
		t.Fatalf("rewritten host port = %s, want %d", port, selectedPort)
	}

	dialer := net.Dialer{Timeout: 2 * time.Second}

	loopbackConnection, err := dialer.DialContext(t.Context(), "tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("rewritten loopback listener is unavailable: %v", err)
	}

	if err := loopbackConnection.Close(); err != nil {
		t.Fatalf("close loopback connection: %v", err)
	}

	physicalConnection, err := dialer.DialContext(t.Context(), "tcp4", net.JoinHostPort(e2eSuite.hostIP, port))
	if err == nil {
		_ = physicalConnection.Close()

		t.Fatalf("rewritten port is reachable on physical address %s", e2eSuite.hostIP)
	}

	e2eSuite.docker(t, e2eSuite.primaryHost, "rm", "--force", containerName)

	removed = true
}

func testTwoHostPortConflict(t *testing.T) {
	t.Helper()

	listener, port := listenOnAllowedPort(t)
	if err := listener.Close(); err != nil {
		t.Fatalf("release selected port: %v", err)
	}

	const primaryContainer = "sbxr-e2e-two-hosts"
	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"create",
		"--name",
		primaryContainer,
		"--publish",
		fmt.Sprintf("%d:8080", port),
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)

	primaryRemoved := false

	t.Cleanup(func() {
		if !primaryRemoved {
			e2eSuite.dockerCleanup(t, e2eSuite.primaryHost, "rm", "--force", primaryContainer)
		}
	})

	e2eSuite.writeHostConfig(t, e2eSuite.secondaryHost)
	result := e2eSuite.cli(t, "host", "create", e2eSuite.secondaryHost, "--yes", "--json")
	requireJSON(t, result.stdout)
	result = e2eSuite.cli(t, "host", "use", e2eSuite.secondaryHost, "--json")
	requireJSON(t, result.stdout)
	result = e2eSuite.cli(t, "env")

	want := "export DOCKER_CONTEXT=sbxr-" + e2eSuite.secondaryHost
	if strings.TrimSpace(result.stdout) != want {
		t.Fatalf("default host env = %q, want %q", strings.TrimSpace(result.stdout), want)
	}

	result = e2eSuite.cli(t, "host", "use", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)

	result = e2eSuite.cli(t, "host", "start", e2eSuite.secondaryHost, "--json")
	requireJSON(t, result.stdout)
	e2eSuite.docker(t, e2eSuite.secondaryHost, "version", "--format", "{{.Server.Version}}")
	e2eSuite.dockerFailure(
		t,
		e2eSuite.secondaryHost,
		"create",
		"--name",
		"sbxr-e2e-two-hosts-conflict",
		"--publish",
		fmt.Sprintf("%d:8080", port),
		e2eSuite.images[busyboxRepository],
		"sleep",
		"60",
	)
	requireHostRunning(t, e2eSuite.primaryHost)
	requireHostRunning(t, e2eSuite.secondaryHost)

	e2eSuite.docker(t, e2eSuite.primaryHost, "rm", "--force", primaryContainer)

	primaryRemoved = true
	result = e2eSuite.cli(t, "host", "stop", e2eSuite.secondaryHost, "--json")
	requireJSON(t, result.stdout)
	result = e2eSuite.cli(t, "host", "remove", e2eSuite.secondaryHost, "--yes", "--json")
	requireJSON(t, result.stdout)

	e2eSuite.removedHosts[e2eSuite.secondaryHost] = true
	e2eSuite.runFailure(t, "docker", "context", "inspect", "sbxr-"+e2eSuite.secondaryHost)
}

func testStoppedHostWakes(t *testing.T) {
	t.Helper()

	result := e2eSuite.cli(t, "host", "stop", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)
	result = e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json")
	requireJSON(t, result.stdout)

	if !strings.Contains(strings.ToLower(result.stdout), "stopped") {
		t.Fatalf("host did not stop: %s", result.stdout)
	}

	e2eSuite.docker(t, e2eSuite.primaryHost, "version", "--format", "{{.Server.Version}}")
	requireHostRunning(t, e2eSuite.primaryHost)
}

func testRemoveLeavesNothing(t *testing.T) {
	t.Helper()

	result := e2eSuite.cli(t, "host", "remove", e2eSuite.primaryHost, "--yes", "--json")
	requireJSON(t, result.stdout)

	e2eSuite.removedHosts[e2eSuite.primaryHost] = true

	e2eSuite.runFailure(t, "docker", "context", "inspect", "sbxr-"+e2eSuite.primaryHost)
	result = e2eSuite.cli(t, "host", "list", "--json")
	requireJSON(t, result.stdout)

	if strings.Contains(result.stdout, e2eSuite.primaryHost) {
		t.Fatalf("removed host remains in host list: %s", result.stdout)
	}

	for _, path := range []string{
		filepath.Join(environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", e2eSuite.primaryHost+".yaml"),
		filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", e2eSuite.primaryHost),
		filepath.Join(environmentValue(e2eSuite.env, "XDG_RUNTIME_DIR"), "sbxr", "hosts", e2eSuite.primaryHost),
	} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("removed host path remains: %s", path)
		}
	}
}

func listenOnAllowedPort(t *testing.T) (net.Listener, int) {
	t.Helper()

	_, registryPortValue, err := net.SplitHostPort(e2eSuite.registryAddr)
	if err != nil {
		t.Fatalf("parse registry address %q: %v", e2eSuite.registryAddr, err)
	}

	registryPort, err := strconv.Atoi(registryPortValue)
	if err != nil {
		t.Fatalf("parse registry port %q: %v", registryPortValue, err)
	}

	for {
		listenConfig := net.ListenConfig{}

		listener, err := listenConfig.Listen(t.Context(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen on host loopback: %v", err)
		}

		port := listener.Addr().(*net.TCPAddr).Port
		if port >= 20000 && port != registryPort {
			return listener, port
		}

		if err := listener.Close(); err != nil {
			t.Fatalf("close disallowed candidate listener: %v", err)
		}
	}
}

func parsePublishedPort(t *testing.T, output string) string {
	t.Helper()

	line := strings.TrimSpace(strings.Split(output, "\n")[0])

	_, port, err := net.SplitHostPort(line)
	if err != nil {
		t.Fatalf("parse published port %q: %v", output, err)
	}

	return port
}

func requireHTTPBody(t *testing.T, url, want string) {
	t.Helper()

	client := &http.Client{Timeout: 10 * time.Second}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}

	if len(body) > 4096 {
		t.Fatalf("GET %s body is larger than 4096 bytes", url)
	}

	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s returned %s: %s", url, response.Status, body)
	}

	if !strings.Contains(string(body), want) {
		t.Fatalf("GET %s body = %q, want substring %q", url, body, want)
	}
}

func requireHostRunning(t *testing.T, host string) {
	t.Helper()
	result := e2eSuite.cli(t, "host", "status", host, "--json")
	requireJSON(t, result.stdout)

	if !strings.Contains(strings.ToLower(result.stdout), "running") {
		t.Fatalf("host %s is not running: %s", host, result.stdout)
	}
}
