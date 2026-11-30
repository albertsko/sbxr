package e2e

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const shortIdle = 3 * time.Second

type stage5Status struct {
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

func idleStatus(t *testing.T) stage5Status {
	t.Helper()

	var status stage5Status

	data := e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json").stdout
	if err := json.Unmarshal([]byte(data), &status); err != nil {
		t.Fatal(err)
	}

	return status
}

func stage5Boot(t *testing.T) string {
	t.Helper()

	path := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", e2eSuite.primaryHost, "vm.json")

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
	out := e2eSuite.run(t, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}", "sbxr-"+e2eSuite.primaryHost).stdout

	endpoint, err := url.Parse(strings.TrimSpace(out))
	if err != nil || endpoint.Scheme != "unix" || !filepath.IsAbs(endpoint.Path) {
		t.Fatalf("invalid Docker socket endpoint: %q", out)
	}

	return endpoint.Path
}

func shortenIdleTimeout(t *testing.T) {
	t.Helper()

	path := filepath.Join(environmentValue(e2eSuite.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", e2eSuite.primaryHost+".yaml")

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

	if err := writeAtomicTestFile(path, bytes.Replace(original, []byte("idle_timeout: 1h"), []byte("idle_timeout: 3s"), 1)); err != nil {
		t.Fatal(err)
	}
}

func stage5WaitOff(t *testing.T, released time.Time) {
	t.Helper()

	deadline := time.Now().Add(time.Minute)

	for {
		status := idleStatus(t)
		if status.Host.State == "stopped" {
			if time.Since(released) < shortIdle || len(status.Host.Processes) != 0 {
				t.Fatalf("premature or incomplete idle stop: %+v", status.Host)
			}

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("not stopped after release: %+v", status.Host)
		}

		time.Sleep(200 * time.Millisecond)
	}
}

func requireHeldActivity(t *testing.T, kinds ...string) {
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

		current := stage5Boot(t)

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

		if !since.IsZero() && time.Since(since) > 2*shortIdle {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("missing held activity %v: %+v", kinds, status.Host)
		}

		time.Sleep(200 * time.Millisecond)
	}
}

func testStage5IdleActivity(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	path := dockerSocketPath(t)
	shortenIdleTimeout(t)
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

		stage5WaitOff(t, released)
	})
	t.Run("paused_container", func(t *testing.T) {
		const name = "sbxr-stage5-paused"
		e2eSuite.docker(t, host, "run", "-d", "--name", name, e2eSuite.images[busyboxRepository], "sleep", "300")
		e2eSuite.docker(t, host, "pause", name)
		requireHeldActivity(t, "containers")

		released := time.Now()

		e2eSuite.docker(t, host, "rm", "-f", name)
		stage5WaitOff(t, released)
	})
	t.Run("shell", func(t *testing.T) {
		reader, writer := io.Pipe()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() {
			_, err := e2eSuite.execute(ctx, e2eSuite.commandTimeout, reader, e2eSuite.binary, "host", "shell", host)
			done <- err
		}()

		defer func() {
			cancel()

			_ = writer.Close()

			<-done
		}()

		requireHeldActivity(t, "host_shell")

		released := time.Now()

		if _, err := io.WriteString(writer, "exit\n"); err != nil {
			t.Fatal(err)
		}

		_ = writer.Close()

		stage5WaitOff(t, released)
	})
}
