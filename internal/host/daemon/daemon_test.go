package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	oldVersion = "1.0.0"
	newVersion = "v2.0.0"
	firstVM    = "first"
)

func TestMain(m *testing.M) {
	if !slices.Equal(os.Args[1:], []string{"_owner", "--daemon"}) {
		os.Exit(m.Run())
	}

	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		os.Exit(2)
	}

	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("launch-%d", os.Getpid())), nil, 0o600); err != nil {
		os.Exit(2)
	}

	Version = newVersion
	if os.Getenv("SBXR_TEST_OLD") != "" {
		Version = oldVersion
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

	err := Serve(ctx, dir, func(_ context.Context, name string, opts Options) error {
		if name == "private" {
			if opts.Agent != "/test/agent" || opts.Env["TEST_TOKEN"] != strings.Repeat("x", 512<<10) {
				return errors.New("missing private boot options")
			}

			return nil
		}

		if opts.Agent != "" || len(opts.Env) != 0 {
			return errors.New("unexpected private boot options")
		}

		if name == "broken" {
			return errors.New("boot failed")
		}

		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, fmt.Append(nil, os.Getpid()), 0o600); err != nil {
			return fmt.Errorf("record pid: %w", err)
		}

		if name == firstVM {
			waitFor(ctx, filepath.Join(dir, "resume"), true)
		}

		return ctx.Err()
	}, func() bool {
		_, err := os.Stat(filepath.Join(dir, "running"))

		return err == nil
	}, nil)

	cancel()

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func TestMaintain(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)

	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()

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

	if err := Start(ctx, dir, "dev"); err != nil {
		t.Fatal(err)
	}

	var owners sync.WaitGroup
	for range 3 {
		owners.Go(func() { Maintain(ctx, dir) })
	}

	time.Sleep(heartbeat + 200*time.Millisecond)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}

	_ = cmd.Wait()

	// A crash leaves the old socket on disk. Wait for a real greeting without launching.
	for {
		var dialer net.Dialer

		conn, err := dialer.DialContext(ctx, "unix", path)
		if err == nil {
			err = greet(ctx, conn)
			conn.Close()
		}

		if err == nil {
			break
		}

		if ctx.Err() != nil {
			t.Fatal("owners did not recover the daemon")
		}

		time.Sleep(20 * time.Millisecond)
	}

	time.Sleep(heartbeat + 200*time.Millisecond)
	cancel()
	owners.Wait()

	launches, err := filepath.Glob(filepath.Join(dir, "launch-*"))
	if err != nil || len(launches) != 2 {
		t.Fatalf("want exactly two launches, got %v: %v", launches, err)
	}

	pid, err := os.ReadFile(filepath.Join(dir, "dev"))
	if err != nil || string(pid) != fmt.Sprint(cmd.Process.Pid) {
		t.Fatalf("start replayed: %q, %v", pid, err)
	}

	if err := os.Remove(running); err != nil {
		t.Fatal(err)
	}

	cleanup, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()

	waitFor(cleanup, path, false)

	if cleanup.Err() != nil {
		t.Fatal("daemon did not exit after owners stopped")
	}
}

func waitFor(ctx context.Context, path string, present bool) {
	for ctx.Err() == nil {
		_, err := os.Stat(path)
		if (err == nil) == present {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartDuringIdleExit(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	gateFile, err := enter(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer gateFile.Close()

	idle := make(chan struct{}, 2)
	done := make(chan error, 1)

	go func() {
		done <- Serve(ctx, dir, func(context.Context, string, Options) error { return nil }, func() bool {
			select {
			case idle <- struct{}{}:
			default:
			}

			return false
		}, nil)
	}()

	// With the gate held, the daemon must return to Accept after checking for idle exit.
	for range 2 {
		select {
		case <-idle:
		case err := <-done:
			t.Fatalf("premature exit: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", filepath.Join(dir, socket))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := greet(ctx, conn); err != nil {
		t.Fatal(err)
	}

	gateFile.Close()

	if err := json.NewEncoder(conn).Encode(request{Name: "dev"}); err != nil {
		t.Fatal(err)
	}

	var message string
	if err := json.NewDecoder(conn).Decode(&message); err != nil || message != "" {
		t.Fatalf("start: %q, %v", message, err)
	}

	if err := <-done; err != nil || ctx.Err() != nil {
		t.Fatalf("idle exit: %v, context: %v", err, ctx.Err())
	}
}

func TestOptions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	opts := Options{Agent: "/test/agent", Env: map[string]string{"TEST_TOKEN": strings.Repeat("x", maxRequest)}}
	if err := Start(ctx, dir, "private", opts); err == nil || err.Error() != "start request exceeds 1 MiB" {
		t.Fatal("expected a size error without private settings")
	}

	if err := Start(ctx, dir, "private", opts, opts); err == nil {
		t.Fatal("accepted multiple option sets")
	}

	opts.Env["TEST_TOKEN"] = strings.Repeat("x", 512<<10)
	if err := Start(ctx, dir, "private", opts); err != nil {
		t.Fatal(err)
	}

	if err := Start(ctx, dir, "plain"); err != nil {
		t.Fatal(err)
	}

	waitFor(ctx, filepath.Join(dir, socket), false)
}

func TestOnDemand(t *testing.T) {
	dir := t.TempDir()

	t.Setenv("XDG_RUNTIME_DIR", dir)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	first := make(chan error, 1)
	go func() { first <- Start(ctx, dir, "first") }()

	waitFor(ctx, filepath.Join(dir, "first"), true)

	if err := Start(ctx, dir, "first"); err == nil || err.Error() != "first is already starting" {
		t.Fatalf("duplicate start: %v", err)
	}

	var starts sync.WaitGroup
	for _, name := range []string{"second", "third"} {
		starts.Go(func() {
			if err := Start(ctx, dir, name); err != nil {
				t.Error(err)
			}
		})
	}

	time.Sleep(350 * time.Millisecond)

	if _, err := os.Stat(filepath.Join(dir, "second")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("second boot started before first finished")
	}

	for _, file := range []string{"running", "resume"} {
		if err := os.WriteFile(filepath.Join(dir, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := <-first; err != nil {
		t.Fatal(err)
	}

	starts.Wait()
	time.Sleep(350 * time.Millisecond)

	if err := Start(ctx, dir, "fourth"); err != nil {
		t.Fatal(err)
	}

	var pid string

	for _, name := range []string{"first", "second", "third", "fourth"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		if pid != "" && pid != string(data) {
			t.Fatal("multiple daemons served starts")
		}

		pid = string(data)
	}

	if err := Start(ctx, dir, "broken"); err == nil || err.Error() != "boot failed" {
		t.Fatalf("boot failure: %v", err)
	}

	if err := os.Remove(filepath.Join(dir, "running")); err != nil {
		t.Fatal(err)
	}

	waitFor(ctx, filepath.Join(dir, socket), false)

	if ctx.Err() != nil {
		t.Fatal("daemon did not exit")
	}
}
