package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		candidate, running string
		want               bool
	}{
		{newVersion, "1.9.9", true},
		{"2.0.0", "v2.0.0-rc.2", true},
		{"1.0.0+build.2", "1.0.0+build.1", false},
		{oldVersion, newVersion, false},
		{"v2", oldVersion, false},
		{newVersion, "v1.0", false},
		{"dev", oldVersion, false},
		{"v1.0.0", "unknown", false},
		{"v2.01.0", oldVersion, false},
	} {
		if newer(tc.candidate, tc.running) != tc.want {
			t.Errorf("newer(%q, %q): want %v", tc.candidate, tc.running, tc.want)
		}
	}
}

func TestLaunchEnv(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "private")
	t.Setenv("TOKEN", "private")
	t.Setenv("LC_SECRET", "private")
	t.Setenv("XDG_CONFIG_HOME", "/config")
	t.Setenv("LC_ALL", "C")

	env := launchEnv()
	for _, key := range []string{"SSH_AUTH_SOCK", "TOKEN", "LC_SECRET"} {
		if slices.Contains(env, key+"=private") {
			t.Errorf("inherited %s", key)
		}
	}

	if !slices.Contains(env, "XDG_CONFIG_HOME=/config") || !slices.Contains(env, "LC_ALL=C") {
		t.Fatal("lost configuration or locale")
	}
}

func TestUpgrade(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("SBXR_TEST_OLD", "true")

	old := Version

	Version = newVersion
	defer func() { Version = old }()

	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()

	if _, err := Inspect(ctx, dir); err == nil {
		t.Fatal("inspection launched a daemon")
	}

	running := filepath.Join(dir, "running")
	if err := os.WriteFile(running, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(ctx, binary, "_owner", "--daemon")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, socket)
	waitFor(ctx, path, true)

	if v, err := Inspect(ctx, dir); err != nil || v != oldVersion {
		t.Fatalf("inspect old daemon: %q, %v", v, err)
	}

	conn, err := connect(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := json.NewEncoder(conn).Encode(request{Name: firstVM}); err != nil {
		t.Fatal(err)
	}

	waitFor(ctx, filepath.Join(dir, firstVM), true)

	var clients sync.WaitGroup
	for _, name := range []string{"next", "another"} {
		clients.Go(func() {
			if err := Start(ctx, dir, name); err != nil {
				t.Error(err)
			}
		})
	}

	waitFor(ctx, path, false)

	if _, err := os.Stat(filepath.Join(dir, "next")); !os.IsNotExist(err) {
		t.Error("new start ran before drain")
	}

	if err := os.WriteFile(filepath.Join(dir, "resume"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var message string
	if err := json.NewDecoder(conn).Decode(&message); err != nil || message != "" {
		t.Errorf("old start: %q, %v", message, err)
	}

	clients.Wait()

	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	if v, err := Inspect(ctx, dir); err != nil || v != Version {
		t.Fatalf("inspect new daemon: %q, %v", v, err)
	}

	launches, err := filepath.Glob(filepath.Join(dir, "launch-*"))
	if err != nil || len(launches) != 2 {
		t.Fatalf("want exactly two launches, got %v: %v", launches, err)
	}

	pid, err := os.ReadFile(filepath.Join(dir, firstVM))
	if err != nil || string(pid) != fmt.Sprint(cmd.Process.Pid) {
		t.Fatal("replayed old start")
	}

	os.Remove(running)
	waitFor(ctx, path, false)
}

func TestShutdown(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()

	server, shutdown := context.WithCancel(ctx)
	defer shutdown()

	ready := make(chan struct{})
	finish := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- Serve(server, dir, func(boot context.Context, _ string, _ Options) error {
			close(ready)
			<-finish

			return boot.Err()
		}, func() bool { return true }, func(ctx context.Context) error {
			if err := Start(ctx, dir, "late"); err == nil {
				return errors.New("accepted a start while stopping owners")
			}

			return nil
		})
	}()

	path := filepath.Join(dir, socket)
	waitFor(ctx, path, true)

	result := make(chan error, 1)
	go func() { result <- Start(ctx, dir, "dev") }()

	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	shutdown()
	waitFor(ctx, path, false)

	if err := Start(ctx, dir, "other"); err == nil {
		t.Error("accepted a start during shutdown")
	}

	close(finish)

	if err := <-result; err != nil {
		t.Errorf("interrupted pending start: %v", err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
