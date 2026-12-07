package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
)

func TestResolveVersion(t *testing.T) {
	t.Parallel()

	const devVersion = "dev"

	withVersion := func(v string) *debug.BuildInfo {
		return &debug.BuildInfo{
			GoVersion: "",
			Path:      "",
			Main: debug.Module{
				Path:    "",
				Version: v,
				Sum:     "",
				Replace: nil,
			},
			Deps:     nil,
			Settings: nil,
		}
	}

	tests := []struct {
		name   string
		linked string
		info   *debug.BuildInfo
		want   string
	}{
		{name: "goreleaser version wins", linked: "1.2.3", info: withVersion("v9.9.9"), want: "1.2.3"},
		{name: "go install version", linked: devVersion, info: withVersion("v1.4.0"), want: "v1.4.0"},
		{name: "local build", linked: devVersion, info: withVersion("(devel)"), want: devVersion},
		{name: "empty module version", linked: devVersion, info: withVersion(""), want: devVersion},
		{name: "no build info", linked: devVersion, info: nil, want: devVersion},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := resolveVersion(tt.linked, tt.info); got != tt.want {
				t.Errorf("resolveVersion(%q, %v) = %q, want %q", tt.linked, tt.info, got, tt.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"--help"}, {"--version"}} {
		var stdout, stderr bytes.Buffer
		if err := run(args, &stdout, &stderr); err != nil {
			t.Fatal(err)
		}

		want := "Run isolated VMs"
		if len(args) != 0 && args[0] == "--version" {
			want = "sbxr version " + version
		}

		if !strings.Contains(stdout.String(), want) || stderr.Len() != 0 {
			t.Fatalf("run(%v): stdout = %q, stderr = %q", args, stdout.String(), stderr.String())
		}
	}
}

func TestDaemonProcessExit(t *testing.T) {
	const terminateMode = "terminate"

	t.Parallel()

	for _, mode := range []string{terminateMode, "detach"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			//nolint:usetesting // macOS Unix sockets require a short home path.
			home, err := os.MkdirTemp("/tmp", "sx-d-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(home)

			runDir := filepath.Join(home, ".sbxr", "run")
			if runtime.GOOS == "linux" {
				runDir = filepath.Join(home, "sbxr")
			}

			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDaemonCommandHelper$")

			child.Env = append(
				os.Environ(),
				"SBXR_TEST_DAEMON_COMMAND=1",
				"HOME="+home,
				"XDG_STATE_HOME="+filepath.Join(home, "state"),
				"XDG_RUNTIME_DIR="+home,
			)

			var output bytes.Buffer

			child.Stdout = &output

			child.Stderr = &output
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer child.Process.Kill()

			done := make(chan error, 1)
			go func() { done <- child.Wait() }()

			client := daemon.Client{Run: runDir}
			deadline := time.Now().Add(5 * time.Second)

			for {
				select {
				case err := <-done:
					t.Fatalf("daemon exited before ready: %v: %s", err, output.String())
				default:
				}

				if _, _, err := client.List(t.Context()); err == nil {
					break
				}

				if time.Now().After(deadline) {
					t.Fatal("daemon did not bind")
				}

				time.Sleep(5 * time.Millisecond)
			}

			info, err := os.Stat(filepath.Join(runDir, "daemon.sock"))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("socket permissions: %v %v", info, err)
			}

			if mode == terminateMode {
				if err := child.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := client.Detach(t.Context(), "dev"); err != nil {
					t.Fatal(err)
				}
			}

			select {
			case err := <-done:
				if mode == terminateMode && err != nil {
					t.Fatalf("SIGTERM exit: %v %s", err, output.String())
				}

				if mode == "detach" {
					exit, ok := errors.AsType[*exec.ExitError](err)
					if !ok || exit.ExitCode() != 1 {
						t.Fatalf("detach exit: %v %s", err, output.String())
					}
				}
			case <-time.After(5 * time.Second):
				t.Fatal("daemon failed to exit")
			}

			if _, err := os.Lstat(filepath.Join(runDir, "daemon.sock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("socket remains: %v", err)
			}
		})
	}
}

func TestDaemonCommandHelper(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_TEST_DAEMON_COMMAND") != "1" {
		return
	}

	os.Args = []string{"sbxr", "__daemon"}

	main()
}
