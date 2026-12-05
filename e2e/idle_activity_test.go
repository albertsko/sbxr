package e2e

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
)

const shortIdle = 3 * time.Second

type idleObservation struct {
	Host struct {
		State string `json:"state"`
		Idle  struct {
			Phase              string `json:"phase"`
			LastWakeDurationMS *int64 `json:"last_wake_duration_ms"`
			Activity           []struct {
				Kind  string `json:"kind"`
				Count int    `json:"count"`
			} `json:"activity"`
		} `json:"idle"`
		Processes []struct {
			Name string `json:"name"`
			PID  int    `json:"pid"`
		} `json:"processes"`
	} `json:"host"`
}

func idleStatus(t *testing.T) idleObservation {
	t.Helper()

	var status idleObservation

	data := e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json").stdout
	if err := json.Unmarshal([]byte(data), &status); err != nil {
		t.Fatal(err)
	}

	return status
}

func idleBoot(t *testing.T) string {
	t.Helper()

	path := filepath.Join(
		environmentValue(e2eSuite.env, "XDG_STATE_HOME"),
		"sbxr",
		"hosts",
		e2eSuite.primaryHost,
		"vm.json",
	)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var state struct {
		Boot string `json:"guest_boot_id"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}

	return state.Boot
}

func dockerSocketPath(t *testing.T) string {
	t.Helper()
	out := e2eSuite.run(
		t,
		"docker",
		"context",
		"inspect",
		"--format",
		"{{.Endpoints.docker.Host}}",
		"sbxr-"+e2eSuite.primaryHost,
	).stdout

	endpoint, err := url.Parse(strings.TrimSpace(out))
	if err != nil || endpoint.Scheme != "unix" || !filepath.IsAbs(endpoint.Path) {
		t.Fatalf("invalid Docker socket endpoint: %q", out)
	}

	return endpoint.Path
}

func shortenIdleTimeout(t *testing.T) {
	t.Helper()
	setSuiteIdleTimeout(t, shortIdle)
}

func setSuiteIdleTimeout(t *testing.T, timeout time.Duration) {
	t.Helper()

	path := filepath.Join(
		environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"),
		"sbxr",
		"hosts",
		e2eSuite.primaryHost+".yaml",
	)

	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(original, []byte("idle_timeout: 1h")) {
		t.Fatal("expected the standard suite host timeout")
	}

	t.Cleanup(func() {
		if err := writeAtomicTestFile(path, original); err != nil {
			t.Error(err)
		}
	})

	if err := writeAtomicTestFile(
		path,
		bytes.Replace(original, []byte("idle_timeout: 1h"), []byte("idle_timeout: "+timeout.String()), 1),
	); err != nil {
		t.Fatal(err)
	}
}

func waitIdleOff(t *testing.T, released time.Time) {
	t.Helper()
	waitOffAfter(t, released, shortIdle)
}

func waitOffAfter(t *testing.T, released time.Time, timeout time.Duration) {
	t.Helper()

	// UDP peers can remain live for their production two-minute inactivity timeout.
	deadline := time.Now().Add(3 * time.Minute)

	for {
		status := idleStatus(t)
		if status.Host.State == "stopped" {
			if time.Since(released) < timeout || len(status.Host.Processes) != 0 {
				t.Fatalf("premature or incomplete idle stop: %+v", status.Host)
			}

			return
		}

		if time.Now().After(deadline) {
			logIdleAgentDiagnostics(t, status)
			t.Fatalf("not stopped after release: %+v", status.Host)
		}

		time.Sleep(200 * time.Millisecond)
	}
}

func requireHeldActivity(t *testing.T, kinds ...string) {
	t.Helper()
	requireHeldFor(t, shortIdle, kinds...)
}

func requireHeldFor(t *testing.T, timeout time.Duration, kinds ...string) {
	t.Helper()

	var (
		since time.Time
		boot  string
	)

	deadline := time.Now().Add(time.Minute)

	for {
		status := idleStatus(t)

		present := make(map[string]bool)
		for _, activity := range status.Host.Idle.Activity {
			present[activity.Kind] = activity.Count > 0
		}

		current := idleBoot(t)

		ready := current != "" && status.Host.State == "running"
		for _, kind := range kinds {
			ready = ready && present[kind]
		}

		if !since.IsZero() && (!ready || current != boot) {
			t.Fatalf("lost boot or held activity %v: %+v", kinds, status.Host)
		}

		if ready && since.IsZero() {
			since, boot = time.Now(), current
		}

		if !since.IsZero() && time.Since(since) > 2*timeout {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("missing held activity %v: %+v", kinds, status.Host)
		}

		time.Sleep(200 * time.Millisecond)
	}
}

func testIdleActivity(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	path := dockerSocketPath(t)
	shortenIdleTimeout(t)
	t.Run("network_relays", testNetworkActivity)
	t.Run("docker_streams", testDockerStreams)
	t.Run("build", testBuild)
	t.Run("silent_socket", func(t *testing.T) {
		e2eSuite.docker(t, host, "version")

		var dialer net.Dialer

		conn, err := dialer.DialContext(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		requireHeldActivity(t, "docker_connections")

		released := time.Now()

		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}

		waitIdleOff(t, released)
	})
	t.Run("paused_container", func(t *testing.T) {
		const name = "sbxr-paused"
		e2eSuite.docker(t, host, "run", "-d", "--name", name, e2eSuite.images[busyboxRepository], "sleep", "300")
		e2eSuite.docker(t, host, "pause", name)
		requireHeldActivity(t, "containers")

		released := time.Now()

		e2eSuite.docker(t, host, "rm", "-f", name)
		waitIdleOff(t, released)
	})
	t.Run("shell", func(t *testing.T) {
		e2eSuite.docker(t, host, "version")

		ctx, cancel := context.WithTimeout(t.Context(), e2eSuite.commandTimeout)
		defer cancel()

		cmd := shellCommand(ctx, host)

		var output bytes.Buffer

		cmd.Stdout, cmd.Stderr = &output, &output

		writer, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()

		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		defer func() {
			if t.Failed() {
				cancel()
			}

			if err := cmd.Wait(); err != nil {
				t.Errorf("guest activity shell: %v\n%s", err, &output)
			}
		}()

		requireHeldActivity(t, "host_shell")

		released := time.Now()

		if _, err := io.WriteString(writer, "exit\n"); err != nil {
			t.Fatal(err)
		}

		waitIdleOff(t, released)
	})
}

func testNetworkActivity(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	listener, port := listenOnAllowedPort(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	address := fmt.Sprintf("127.0.0.1:%d", port)
	publish := address + ":8080"

	const name = "sbxr-relays"
	e2eSuite.docker(
		t,
		host,
		"run",
		"-d",
		"--name",
		name,
		"-p",
		publish+"/tcp",
		"-p",
		publish+"/udp",
		e2eSuite.images[clientRepository],
		"-mode",
		testclient.ModeIdleFlows,
		"-address",
		e2eSuite.testNetwork.Addresses.HTTP,
		"-name",
		e2eSuite.testNetwork.Addresses.DNS,
		"-timeout",
		"180s",
	)
	requireHeldActivity(t, "egress_tcp", "egress_udp", "dns_queries")

	var dialer net.Dialer

	tcp, err := dialer.DialContext(t.Context(), "tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()

	udp, err := dialer.DialContext(t.Context(), "udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()

	if _, err := udp.Write([]byte("activity")); err != nil {
		t.Fatal(err)
	}

	requireHeldActivity(t, "published_tcp", "published_udp")

	released := time.Now()

	e2eSuite.docker(t, host, "rm", "-f", name)
	waitIdleOff(t, released)
}

func testDockerStreams(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost

	const name = "sbxr-streams"
	e2eSuite.docker(t, host, "run", "-di", "--name", name, e2eSuite.images[busyboxRepository], "cat")
	e2eSuite.docker(t, host, "exec", "-d", name, "sleep", "180")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		_, err := e2eSuite.execute(
			ctx,
			e2eSuite.commandTimeout,
			nil,
			"docker",
			dockerCommand(host, "attach", "--no-stdin", name)...)
		done <- err
	}()

	defer func() {
		cancel()
		<-done
	}()

	requireHeldActivity(t, "attach", "exec", "containers", "guest_docker_connections", "docker_connections")

	released := time.Now()

	e2eSuite.docker(t, host, "rm", "-f", name)
	waitIdleOff(t, released)
}

func testBuild(t *testing.T) {
	t.Helper()
	dir := t.TempDir()

	content := "FROM " + e2eSuite.images[busyboxRepository] + "\nRUN sleep 20\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := e2eSuite.execute(
			ctx,
			e2eSuite.commandTimeout,
			nil,
			"docker",
			dockerCommand(e2eSuite.primaryHost, "buildx", "build", "--no-cache", dir)...)
		done <- err
	}()

	requireHeldActivity(t, "builds", "buildkit_sessions")

	released := time.Now()

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	waitIdleOff(t, released)
}
