package e2e

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	shards "github.com/albertsko/sbxr/e2e/internal/suite"
	"github.com/albertsko/sbxr/e2e/internal/testclient"
	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	busyboxRepository   = "library/busybox"
	helloRepository     = "testcontainers/helloworld"
	disallowedHostPort  = 19080
	publishedPortTarget = "8080/tcp"
	// nonRootUser is the nobody user and group, which every test image accepts numerically.
	nonRootUser = "65534:65534"
)

type rotateResult struct {
	Generation        uint64   `json:"generation"`
	RestartContainers []string `json:"restart_containers"`
	Pending           bool     `json:"pending"`
}

type containerTrustResult struct {
	Generation uint64            `json:"generation"`
	Injected   []string          `json:"injected"`
	Skipped    map[string]string `json:"skipped"`
}

func TestE2E(t *testing.T) { //nolint:paralleltest // The real-VM suite owns process-wide state and deliberately runs serially.
	executedTest.Add(1)

	const (
		core      = "core"
		egress    = "egress"
		lifecycle = "lifecycle"
		recovery  = "recovery"
	)

	type step struct {
		name  string
		shard string
		run   func(*testing.T)
	}

	steps := []step{
		{name: "initialize", run: testInitialize},
		{name: "shell_resize", shard: core, run: testShellResize},
		{name: "golden_path", shard: core, run: testGoldenPath},
		{name: "container_trust_rotation", shard: core, run: testContainerTrustRotation},
		{name: "credentials", shard: core, run: testCredentials},
		{name: "egress_golden_path", shard: egress, run: testEgressGoldenPath},
		{name: "egress_bypass_security", shard: egress, run: testEgressBypassSecurity},
		{name: "docker_workflows", shard: core, run: testDockerWorkflows},
		{name: "port_policy", shard: egress, run: testPortPolicy},
		{name: "stopped_host_wakes", shard: lifecycle, run: testStoppedHostWakes},
		{name: "dns_refresh", shard: egress, run: testDNSRefresh},
		{name: "resume", shard: lifecycle, run: testResume},
		{name: "queued_resume", shard: lifecycle, run: testQueuedResume},
		{name: "live_rpc", shard: lifecycle, run: testLiveRPC},
		{name: "pull_idle", shard: lifecycle, run: testPullIdle},
		{name: "idle_activity", shard: lifecycle, run: testIdleActivity},
		{name: "shared_wake", shard: recovery, run: testSharedWake},
		{name: "failed_wake", shard: recovery, run: testFailedWake},
		{name: "crash_after_idle", shard: recovery, run: testCrashAfterIdle},
		{name: "crash_boundaries", shard: recovery, run: testCrashBoundaries},
		{name: "remove_leaves_nothing", run: testRemoveLeavesNothing},
	}

	steps, err := shards.Select(steps, func(s step) string { return s.shard },
		func(s step) string { return s.name }, os.Getenv("SBXR_E2E_SHARD"))
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range steps {
		if !t.Run(step.name, step.run) {
			t.FailNow()
		}
		// The remaining idle, RPC and crash tests do not contact the HTTPS fixture.
		if step.name == "resume" && os.Getenv("SBXR_E2E_HTTPS_LOCK") == "1" {
			if err := e2eSuite.testNetwork.ReleaseHTTPS(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func testContainerTrustRotation(t *testing.T) {
	t.Helper()

	const containerName = "sbxr-e2e-trust"

	host := e2eSuite.primaryHost
	busybox := e2eSuite.images[busyboxRepository]
	e2eSuite.docker(
		t,
		host,
		"run",
		"--detach",
		"--name",
		containerName,
		busybox,
		"sleep",
		"300",
	)
	t.Cleanup(func() {
		e2eSuite.dockerCleanup(t, host, "rm", "--force", containerName)
	})

	inspect := e2eSuite.docker(t, host, "inspect", "--format", "{{.Id}}", containerName)

	containerID := strings.TrimSpace(inspect.stdout)
	if containerID == "" {
		t.Fatal("trust container has no immutable ID")
	}

	before := doctorContainerResult(t, host, containerID)
	if before.Generation == 0 {
		t.Fatal("container trust generation is zero")
	}

	if len(before.Injected) == 0 {
		t.Fatal("container trust report has no injected variables")
	}

	certificate := e2eSuite.docker(t, host, "exec", containerName, "cat", "/run/sbxr/ca.pem")
	if !strings.Contains(certificate.stdout, "BEGIN CERTIFICATE") {
		t.Fatal("container CA mount contains no certificate")
	}

	if strings.Contains(certificate.stdout, "PRIVATE KEY") {
		t.Fatal("container CA mount contains private key material")
	}

	requireNonRootTrustRead(t, host, containerName)

	exportBefore := filepath.Join(e2eSuite.root, "ca-before.pem")
	e2eSuite.cli(t, "ca", "export", host, "--output", exportBefore, "--json")

	rotate := e2eSuite.cli(t, "ca", "rotate", host, "--json")
	requireJSON(t, rotate.stdout)

	var rotated rotateResult
	if err := json.Unmarshal([]byte(rotate.stdout), &rotated); err != nil {
		t.Fatalf("decode CA rotation: %v", err)
	}

	if rotated.Pending {
		t.Fatal("running host CA rotation remained pending")
	}

	if rotated.Generation <= before.Generation {
		t.Fatalf("rotated generation = %d, want greater than %d", rotated.Generation, before.Generation)
	}

	if !slices.Contains(rotated.RestartContainers, containerID) {
		t.Fatalf("rotation restart containers = %q, want %q", rotated.RestartContainers, containerID)
	}

	after := doctorContainerResult(t, host, containerID)
	if after.Generation != rotated.Generation {
		t.Fatalf("container generation = %d, want %d", after.Generation, rotated.Generation)
	}

	exportAfter := filepath.Join(e2eSuite.root, "ca-after.pem")
	e2eSuite.cli(t, "ca", "export", host, "--output", exportAfter, "--json")

	beforePEM, err := os.ReadFile(exportBefore)
	if err != nil {
		t.Fatal(err)
	}

	afterPEM, err := os.ReadFile(exportAfter)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(beforePEM, afterPEM) {
		t.Fatal("CA export did not change across rotation")
	}

	if bytes.Contains(afterPEM, []byte("PRIVATE KEY")) {
		t.Fatal("CA export contains private key material")
	}

	requireNonRootTrustRead(t, host, containerName)

	testLiveContainerTrustDefault(t, host, busybox, rotated.Generation)
}

// requireNonRootTrustRead checks that a non-root process can read every public trust file.
func requireNonRootTrustRead(t *testing.T, host, containerName string) {
	t.Helper()

	for _, name := range []string{"ca.pem", "ca-bundle.pem"} {
		result := e2eSuite.docker(t, host, "exec", "--user", nonRootUser, containerName, "cat", "/run/sbxr/"+name)
		if !strings.Contains(result.stdout, "BEGIN CERTIFICATE") {
			t.Fatalf("non-root read of /run/sbxr/%s returned no certificate", name)
		}
	}
}

func testLiveContainerTrustDefault(
	t *testing.T,
	host, image string,
	generation uint64,
) {
	t.Helper()

	configPath := hostConfigPath(host)

	original, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := writeAtomicTestFile(configPath, original); err != nil {
			t.Errorf("restore host config: %v", err)
		}
	})

	disabled := append(bytes.Clone(original), []byte("ca_trust:\n  inject: false\n")...)
	if err := writeAtomicTestFile(configPath, disabled); err != nil {
		t.Fatal(err)
	}

	waitForContainerTrustMount(t, host, image, false, nil)

	onReport := waitForContainerTrustMount(
		t,
		host,
		image,
		true,
		[]string{"--label", "dev.sbxr.ca-trust=on"},
	)
	if onReport.Generation != generation || len(onReport.Injected) == 0 {
		t.Fatalf("explicit trust-on report = %+v, want generation %d", onReport, generation)
	}

	if err := writeAtomicTestFile(configPath, original); err != nil {
		t.Fatal(err)
	}

	waitForContainerTrustMount(t, host, image, true, nil)
	waitForContainerTrustMount(
		t,
		host,
		image,
		false,
		[]string{"--label", "dev.sbxr.ca-trust=off"},
	)
}

func waitForContainerTrustMount(
	t *testing.T,
	host, image string,
	want bool,
	createArgs []string,
) containerTrustResult {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for attempt := 1; ; attempt++ {
		containerName := fmt.Sprintf("sbxr-e2e-trust-default-%d", attempt)
		arguments := make([]string, 0, 5+len(createArgs))
		arguments = append(arguments, "create", "--name", containerName)
		arguments = append(arguments, createArgs...)
		arguments = append(arguments, image, "sleep", "60")

		e2eSuite.docker(t, host, arguments...)
		inspect := e2eSuite.docker(t, host, "inspect", containerName)
		hasTrust := strings.Contains(inspect.stdout, "/run/sbxr")

		var report containerTrustResult

		if hasTrust {
			result := e2eSuite.docker(t, host, "inspect", "--format", "{{.Id}}", containerName)
			report = doctorContainerResult(t, host, strings.TrimSpace(result.stdout))
		}

		e2eSuite.docker(t, host, "rm", "--force", containerName)

		if hasTrust == want {
			return report
		}

		if time.Now().After(deadline) {
			t.Fatalf("container trust mount = %t, want %t", hasTrust, want)
		}

		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-t.Context().Done():
			timer.Stop()
			t.Fatal(t.Context().Err())
		case <-timer.C:
		}
	}
}

func writeAtomicTestFile(path string, content []byte) error {
	temp := path + ".e2e.tmp"
	if err := os.WriteFile(temp, content, 0o600); err != nil {
		return fmt.Errorf("write temporary test file: %w", err)
	}

	if err := os.Rename(temp, path); err != nil {
		return fmt.Errorf("replace test file: %w", err)
	}

	return nil
}

func doctorContainerResult(t *testing.T, host, containerID string) containerTrustResult {
	t.Helper()

	result := e2eSuite.cli(
		t,
		"doctor",
		"--container",
		containerID,
		"--host",
		host,
		"--json",
	)
	requireJSON(t, result.stdout)

	var report containerTrustResult
	if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
		t.Fatalf("decode container trust report: %v", err)
	}

	return report
}

func testInitialize(t *testing.T) {
	t.Helper()

	result := e2eSuite.cli(t, "init", "--yes", "--json")
	requireJSON(t, result.stdout)

	e2eSuite.initialized = true

	if err := e2eSuite.configureFixtureUnit(t.Context()); err != nil {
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

	e2eSuite.docker(t, e2eSuite.primaryHost, "pull", e2eSuite.images[busyboxRepository]) // Every shard uses --pull=never.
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
		{name: "stdin_eof", run: testDockerStdinEOF},
		{name: "scratch_build", run: testScratchBuild},
		{name: "buildkit_ca_secret", run: testBuildKitCASecret},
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

func testBuildKitCASecret(t *testing.T) {
	t.Helper()
	runBuildTrustGate(t)
}

func testCompose(t *testing.T) {
	t.Helper()

	// Bake grants file reads beneath Docker's working directory, not beneath --file.
	projectDirectory, err := os.MkdirTemp(e2eSuite.repoRoot, ".sbxr-compose-") //nolint:usetesting // t.TempDir is outside the Bake working directory.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(projectDirectory); err != nil {
			t.Error(err)
		}
	})

	buildDirectory := filepath.Join(projectDirectory, "build")
	if err := os.Mkdir(buildDirectory, 0o700); err != nil {
		t.Fatal(err)
	}

	exportPath := filepath.Join(projectDirectory, "compose-build-ca.pem")
	e2eSuite.cli(
		t,
		"ca",
		"export",
		e2eSuite.primaryHost,
		"--output",
		exportPath,
		"--json",
	)

	dockerfile := fmt.Sprintf(`FROM %s
RUN --mount=type=secret,id=sbxr-ca,required=true \
    grep -q "BEGIN CERTIFICATE" /run/secrets/sbxr-ca && \
    ! grep -q "PRIVATE KEY" /run/secrets/sbxr-ca && \
    printf 'compose-build-ok\n' >/proof
RUN test ! -e /run/secrets/sbxr-ca
`, e2eSuite.images[busyboxRepository])
	if err := os.WriteFile(filepath.Join(buildDirectory, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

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
  buildcheck:
    build:
      context: ./build
      secrets:
        - sbxr-ca
    command: ["sh", "-c", "test \"$(cat /proof)\" = compose-build-ok && trap 'exit 0' TERM INT; while :; do sleep 1; done"]
secrets:
  sbxr-ca:
    file: ./compose-build-ca.pem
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
				"--rmi",
				"local",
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

	if !strings.Contains(result.stdout, "web") ||
		!strings.Contains(result.stdout, "helper") ||
		!strings.Contains(result.stdout, "buildcheck") {
		t.Fatalf("Compose did not start every service: %s", result.stdout)
	}

	for _, service := range []string{"web", "helper", "buildcheck"} {
		result = e2eSuite.docker(
			t,
			e2eSuite.primaryHost,
			"compose",
			"--project-name",
			project,
			"--file",
			composePath,
			"ps",
			"--quiet",
			service,
		)

		containerID := strings.TrimSpace(result.stdout)
		if containerID == "" {
			t.Fatalf("Compose service %s has no immutable container ID", service)
		}

		report := doctorContainerResult(t, e2eSuite.primaryHost, containerID)
		if report.Generation == 0 || len(report.Injected) == 0 {
			t.Fatalf("Compose service %s trust report = %+v", service, report)
		}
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
		"--rmi",
		"local",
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

	buildContext := t.TempDir()
	exportPath := filepath.Join(e2eSuite.root, "testcontainers-build-ca.pem")
	archivePath := filepath.Join(t.TempDir(), "image.tar")
	tag := "sbxr-e2e-testcontainers:" + strconv.Itoa(os.Getpid())

	e2eSuite.cli(
		t,
		"ca",
		"export",
		e2eSuite.primaryHost,
		"--output",
		exportPath,
		"--json",
	)

	caBundle, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}

	hostCAPEM, hostCADER := hostCAFromBundle(t, caBundle)

	dockerfile := fmt.Sprintf(`FROM %s AS trust-check
RUN --mount=type=secret,id=sbxr-ca,required=true \
    grep -q "BEGIN CERTIFICATE" /run/secrets/sbxr-ca && \
    ! grep -q "PRIVATE KEY" /run/secrets/sbxr-ca && \
    printf 'testcontainers-prebuild-ok\n' >/proof
RUN test ! -e /run/secrets/sbxr-ca

FROM %s
COPY --from=trust-check /proof /sbxr-build-proof
`, e2eSuite.images[busyboxRepository], e2eSuite.images[helloRepository])
	if err := os.WriteFile(
		filepath.Join(buildContext, "Dockerfile"),
		[]byte(dockerfile),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"buildx",
		"build",
		"--no-cache",
		"--provenance=false",
		"--secret",
		"id=sbxr-ca,src="+exportPath,
		"--tag",
		tag,
		"--load",
		buildContext,
	)
	t.Cleanup(func() {
		e2eSuite.dockerCleanup(t, e2eSuite.primaryHost, "image", "rm", "--force", tag)
	})

	e2eSuite.docker(t, e2eSuite.primaryHost, "image", "save", "--output", archivePath, tag)
	assertDockerArchiveHasNoCA(t, archivePath, hostCAPEM, hostCADER)

	request := testcontainers.ContainerRequest{
		Image:           tag,
		AlwaysPullImage: false,
		ExposedPorts:    []string{publishedPortTarget},
		WaitingFor:      wait.ForHTTP("/").WithPort(publishedPortTarget).WithStartupTimeout(2 * time.Minute),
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

	containerID := container.GetContainerID()
	if containerID == "" {
		t.Fatal("Testcontainers returned no immutable container ID")
	}

	report := doctorContainerResult(t, e2eSuite.primaryHost, containerID)
	if report.Generation == 0 || len(report.Injected) == 0 {
		t.Fatalf("Testcontainers trust report = %+v", report)
	}

	result = e2eSuite.docker(
		t,
		e2eSuite.primaryHost,
		"ps",
		"--filter",
		"label=org.testcontainers.ryuk=true",
		"--quiet",
	)
	if strings.TrimSpace(result.stdout) == "" {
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

	primaryCA := filepath.Join(e2eSuite.root, "primary-isolation-ca.pem")
	secondaryCA := filepath.Join(e2eSuite.root, "secondary-isolation-ca.pem")
	e2eSuite.cli(t, "ca", "export", e2eSuite.primaryHost, "--output", primaryCA, "--json")
	e2eSuite.cli(t, "ca", "export", e2eSuite.secondaryHost, "--output", secondaryCA, "--json")

	primaryPEM, err := os.ReadFile(primaryCA)
	if err != nil {
		t.Fatal(err)
	}

	secondaryPEM, err := os.ReadFile(secondaryCA)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(primaryPEM, secondaryPEM) {
		t.Fatal("two host VMs exported the same CA bundle")
	}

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

	testCrossHostCAIsolation(t, primaryCA)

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

func testCrossHostCAIsolation(t *testing.T, primaryCA string) {
	t.Helper()

	e2eSuite.docker(t, e2eSuite.secondaryHost, "pull", e2eSuite.images[clientRepository])

	const (
		containerName   = "sbxr-e2e-cross-host-ca"
		containerCAPath = "/primary-ca.pem"
	)

	missingSource := filepath.Join(e2eSuite.root, "missing-cross-host-credential")
	addCredential(t, e2eSuite.secondaryHost, missingSource, "0")

	e2eSuite.docker(
		t,
		e2eSuite.secondaryHost,
		"create",
		"--name",
		containerName,
		"--pull=never",
		e2eSuite.images[clientRepository],
		"-mode",
		testclient.ModeHTTPS,
		"-timeout",
		clientTimeout,
		"-address",
		fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, liveName),
		"-name",
		liveName,
		"-host",
		liveName,
		"-ca",
		containerCAPath,
	)
	// Remove the container before the caller removes the secondary host.
	defer e2eSuite.dockerCleanup(t, e2eSuite.secondaryHost, "rm", "--force", containerName)

	e2eSuite.docker(t, e2eSuite.secondaryHost, "cp", primaryCA, containerName+":"+containerCAPath)
	e2eSuite.testNetwork.ClearHTTPSRequests()

	result := e2eSuite.dockerFailure(t, e2eSuite.secondaryHost, "start", "--attach", containerName)
	if !strings.Contains(result.stderr, "certificate signed by unknown authority") {
		t.Fatalf("cross-host CA rejection = %q", result.stderr)
	}

	requireNoCredentialObservation(t)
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
