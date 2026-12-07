package vmrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/vmstore"

	"github.com/albertsko/sbxr/internal/proto"
)

func TestStartupReporterLoss(t *testing.T) {
	t.Parallel()

	for _, duringBoot := range []bool{false, true} {
		t.Run(map[bool]string{false: "ready", true: "during-boot"}[duringBoot], func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			child := exec.CommandContext(ctx, "/bin/sleep", "30")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}

			exited := make(chan error, 1)
			go func() { exited <- child.Wait() }()

			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()

			if duringBoot {
				reader.Close()
			}

			state := &hostControl{stop: make(chan stopRequest), status: proto.Status{State: wantStarting}}
			initialized := make(chan startup)
			done := make(chan error, 1)
			committed := make(chan struct{})
			store, config := portStore(t)
			config.Ports = nil
			lock, err := store.Lock(portVMName)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()

			go func() {
				_, err := superviseHost(ctx, state, child.Process, exited, nil, initialized, writer, func() error {
					if err := store.SavePorts(portVMName, config); err != nil {
						return fmt.Errorf("persist ready ports: %w", err)
					}

					close(committed)

					if !duringBoot {
						reader.Close()
					}

					return nil
				})
				done <- err
			}()

			initialized <- startup{Status: proto.Status{State: wantRunning}}

			select {
			case <-committed:
			case err := <-done:
				t.Fatalf("startup before commit: %v", err)
			case <-time.After(time.Second):
				t.Fatal("startup commit timed out")
			}

			wantSavedPorts(t, store, nil)

			select {
			case err := <-done:
				t.Fatalf("reporter loss killed initialized VM: %v", err)
			case <-time.After(100 * time.Millisecond):
			}

			if err := child.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("VM is dead: %v", err)
			}

			cancel()
			<-done
		})
	}
}

func TestStartupReporterOtherError(t *testing.T) {
	t.Parallel()

	file, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}

	file.Close()

	if err := reportStartup(file, startup{Status: proto.Status{State: wantRunning}}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("unrelated write error lost: %v", err)
	}
}

func TestStartInheritsDiagnostics(t *testing.T) {
	t.Setenv("SBXR_TEST_HOST_DIAGNOSTIC", "1")
	marker := filepath.Join(t.TempDir(), "host.pid")
	t.Setenv("SBXR_TEST_STOPPING_HOST", marker)

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	original := os.Stderr

	os.Stderr = writer
	defer func() { os.Stderr = original; writer.Close() }()

	status, err := Start(t.Context(), vmstore.Store{}, "test", nil)
	if err == nil || status.State != wantStopping {
		t.Fatalf("start = %+v, %v", status, err)
	}

	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}

	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(pid, syscall.SIGKILL)

	const diagnostic = "test host startup diagnostic\n"

	received := make(chan string, 1)
	go func() {
		data := make([]byte, len(diagnostic))

		_, _ = io.ReadFull(reader, data)
		received <- string(data)
	}()

	select {
	case got := <-received:
		if got != diagnostic {
			t.Fatalf("diagnostic = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("VM host diagnostics were discarded")
	}
}

func TestHostSurvivesClosedDiagnosticPipes(t *testing.T) {
	t.Parallel()

	reader, ready, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	reader.Close()
	defer ready.Close()

	stderrReader, stderr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	stderrReader.Close()
	defer stderr.Close()

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostDiagnosticLossHelper$")

	child.Env = append(os.Environ(), "SBXR_TEST_CLOSED_HOST_PIPES=1")
	child.ExtraFiles = []*os.File{ready, ready}

	child.Stderr = stderr
	if err := child.Run(); err != nil {
		t.Fatalf("closed readiness and diagnostic readers killed host: %v", err)
	}
}

func TestHostDiagnosticLossHelper(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_TEST_CLOSED_HOST_PIPES") != "1" {
		return
	}

	if err := Host(t.Context(), vmstore.Store{}, "invalid name", nil); err == nil {
		t.Fatal("invalid fixture name accepted")
	}

	ready := os.NewFile(4, "startup report")
	if err := reportStartup(ready, startup{Status: proto.Status{State: wantRunning}}); err != nil {
		t.Fatal(err)
	}
}
