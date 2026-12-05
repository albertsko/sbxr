package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/registry"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

func testPullIdle(t *testing.T) {
	t.Helper()
	shortenIdleTimeout(t)

	for _, scenario := range []string{"completed", "killed"} {
		if !t.Run(scenario, func(t *testing.T) {
			ref, digest, size := publishPullLayer(t)

			gate, disarm, err := e2eSuite.registry.HoldBlob(digest)
			if err != nil {
				t.Fatal(err)
			}
			defer disarm()

			runGatedPull(t, ref, size, gate, scenario == "killed")
		}) {
			t.FailNow()
		}
	}
}

func publishPullLayer(t *testing.T) (ref, digest string, size int64) {
	t.Helper()

	data := make([]byte, 2<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}

	var archive bytes.Buffer

	w := tar.NewWriter(&archive)
	if err := addBytesToLayer(w, "nonce.bin", data, 0o444); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(archive.Bytes())), nil
	}, tarball.WithCompressedCaching)
	if err != nil {
		t.Fatal(err)
	}

	hash, err := layer.Digest()
	if err != nil {
		t.Fatal(err)
	}

	size, err = layer.Size()
	if err != nil {
		t.Fatal(err)
	}

	image, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.OS, config.Architecture = linuxOS, runtime.GOARCH

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}
	// Pull directly from our server, not a Docker Hub name with a mirror fallback.
	ref = e2eSuite.registryAddr + "/sbxr/pull-idle:" + hash.Hex

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if err := crane.Push(image, ref, crane.Insecure, crane.WithContext(ctx)); err != nil {
		t.Fatal(err)
	}

	return ref, hash.String(), size
}

func runGatedPull(t *testing.T, ref string, size int64, gate *registry.BlobTransfer, kill bool) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "docker", dockerCommand(e2eSuite.primaryHost, "pull", ref)...)
	cmd.Env = e2eSuite.env

	var output bytes.Buffer

	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	var waitErr error

	done := make(chan struct{})

	go func() {
		waitErr = cmd.Wait()

		close(done)
	}()

	defer func() {
		cancel()
		<-done

		if t.Failed() {
			t.Logf("pull client: %v\n%s", waitErr, &output)
		}
	}()

	select {
	case <-gate.Started():
	case <-done:
		t.Fatalf("client exited before the registry flushed real layer bytes: %v", waitErr)
	case <-ctx.Done():
		t.Fatal("no real layer transfer started")
	}

	requireHeldActivity(t, "docker_connections")

	active, prefix := gate.Stats()
	if active == 0 || prefix <= 0 || prefix >= size {
		t.Fatalf("expected incomplete active layer: active=%d bytes=%d/%d", active, prefix, size)
	}

	boot := idleBoot(t)
	after := lastEventID(t)
	released := time.Now()

	if kill {
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("kill Docker pull PID %d: %v", cmd.Process.Pid, err)
		}
	} else {
		gate.Release()
	}

	<-done

	if kill {
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if waitErr == nil || !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatalf("Docker pull was not reaped after SIGKILL: %v", waitErr)
		}
	} else if waitErr != nil {
		t.Fatalf("normal Docker pull failed: %v", waitErr)
	}

	t.Logf("boot=%s layer=%s kill=%t prefix=%d/%d client_pid=%d", boot, ref, kill, prefix, size, cmd.Process.Pid)
	verifyPullQuiet(t, boot, after, released)

	active, written := gate.Stats()
	if active != 0 || (kill && written != prefix) || (!kill && written != size) {
		t.Fatalf(
			"unexpected final registry transfer: active=%d written=%d prefix=%d size=%d killed=%t",
			active,
			written,
			prefix,
			size,
			kill,
		)
	}
}

func verifyPullQuiet(t *testing.T, boot string, after uint64, released time.Time) {
	t.Helper()

	const running, stopped = "running", "stopped"

	path := dockerSocketPath(t)
	runtimeDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	command := e2eSuite.binary + " __vm " + filepath.Join(runtimeDir, "vms", e2eSuite.primaryHost, "vm-config.json")

	var (
		quietEnd time.Time
		prior    string
	)

	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
		var status struct {
			Host struct {
				State string `json:"state"`
				Idle  struct {
					Phase    string     `json:"phase"`
					Reason   string     `json:"reason"`
					Deadline *time.Time `json:"deadline"`
					Activity []struct {
						Kind  string `json:"kind"`
						Count int    `json:"count"`
					} `json:"activity"`
				} `json:"idle"`
			} `json:"host"`
		}

		raw := e2eSuite.cli(t, "host", "status", e2eSuite.primaryHost, "--json").stdout
		if err := json.Unmarshal([]byte(raw), &status); err != nil {
			t.Fatal(err)
		}

		idle := status.Host.Idle

		mark := status.Host.State + "/" + idle.Phase + "/" + idle.Reason
		if mark != prior {
			t.Logf("boot=%s +%s %s activity=%+v", boot, time.Since(released), mark, idle.Activity)
			prior = mark
		}

		if status.Host.State == running {
			if idleBoot(t) != boot || !bootPattern.MatchString(boot) {
				t.Fatal("pull changed the guest boot")
			}

			if idle.Phase == "countdown" {
				if len(idle.Activity) != 0 || idle.Deadline == nil {
					t.Fatalf("incomplete zero observation: %s", raw)
				}

				if idle.Deadline.Before(released.Add(shortIdle)) {
					t.Fatalf("countdown credited time while pull was still held: release=%v, status=%s", released, raw)
				}

				quietEnd = *idle.Deadline
			} else {
				quietEnd = time.Time{}
			}
		} else if quietEnd.IsZero() || time.Now().Before(quietEnd) || time.Since(released) < shortIdle {
			t.Fatalf("VM left running state before verified full quiet interval: %s", raw)
		}

		if idle.Phase == "off" && status.Host.State == stopped && len(workerPIDs(t, command)) == 0 {
			requirePullStopAudit(t, after, quietEnd)
			return
		}

		time.Sleep(100 * time.Millisecond)
	}

	t.Fatalf("boot=%s did not idle-stop after pull: last state=%s", boot, prior)
}

func requirePullStopAudit(t *testing.T, after uint64, quietEnd time.Time) {
	t.Helper()

	path := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "audit", "audit.log")

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var (
		attempt   uint64
		completed bool
	)

	for line := range strings.Lines(string(raw)) {
		var event struct {
			transitionEvent
			Reason string    `json:"reason"`
			Time   time.Time `json:"time"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}

		if event.Host != e2eSuite.primaryHost || event.ID <= after || !strings.HasPrefix(event.Kind, "idle_stop_") {
			continue
		}

		t.Logf("idle audit: %s attempt=%d cause=%s", event.Kind, event.Attempt, event.Reason)

		if event.Reason != "idle_timeout" || event.Time.Before(quietEnd) || completed {
			t.Fatalf("unexpected idle stop: %+v, quiet deadline=%v", event, quietEnd)
		}

		switch {
		case event.Kind == "idle_stop_started" && attempt == 0 && event.Attempt != 0:
			attempt = event.Attempt
		case event.Kind == "idle_stop_completed" && attempt != 0 && event.Attempt == attempt:
			completed = true
		default:
			t.Fatalf("unexpected idle stop sequence: %+v", event)
		}
	}

	if !completed {
		t.Fatal("missing completed idle_timeout audit pair")
	}
}
