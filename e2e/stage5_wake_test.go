package e2e

import (
	"bufio"
	"bytes"
	"context"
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
)

type transitionEvent struct {
	ID      uint64 `json:"id"`
	Host    string `json:"host"`
	Kind    string `json:"kind"`
	Attempt uint64 `json:"attempt"`
}

func wakeEvents(t *testing.T, after uint64) []transitionEvent {
	t.Helper()

	path := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "audit", "audit.log")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var events []transitionEvent

	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}

		var event transitionEvent
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}

		if event.Host == e2eSuite.primaryHost && event.ID > after {
			events = append(events, event)
		}
	}

	return events
}

func lastEventID(t *testing.T) uint64 {
	t.Helper()

	events := wakeEvents(t, 0)
	if len(events) == 0 {
		return 0
	}

	return events[len(events)-1].ID
}

func requireWakePair(t *testing.T, after uint64, outcome string) {
	t.Helper()

	events := slices.DeleteFunc(wakeEvents(t, after), func(e transitionEvent) bool {
		return !strings.HasPrefix(e.Kind, "wake_")
	})
	if len(events) != 2 || events[0].Kind != "wake_started" || events[1].Kind != outcome ||
		events[0].Attempt == 0 || events[0].Attempt != events[1].Attempt {
		t.Fatalf("expected a single wake_started/%s pair, got %+v", outcome, events)
	}
}

// pingDocker sends exactly one request. A Docker SDK or HTTP transport might retry.
func pingDocker(ctx context.Context, path string) error {
	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("connect to Docker: %w", err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(125 * time.Second)); err != nil {
		return fmt.Errorf("set ping deadline: %w", err)
	}

	if _, err := io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost: docker\r\nConnection: close\r\n\r\n"); err != nil {
		return fmt.Errorf("write ping: %w", err)
	}

	reply, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return fmt.Errorf("read ping: %w", err)
	}
	defer reply.Body.Close()

	body, err := io.ReadAll(io.LimitReader(reply.Body, 256))
	if err != nil {
		return fmt.Errorf("read ping body: %w", err)
	}

	if reply.StatusCode != http.StatusOK || string(body) != "OK" {
		return fmt.Errorf("unexpected Docker ping: %d %q", reply.StatusCode, body)
	}

	return nil
}

func testStage5SharedWake(t *testing.T) {
	t.Helper()
	requireResumeBuild(t)

	host := e2eSuite.primaryHost
	e2eSuite.docker(t, host, "info")
	path := dockerSocketPath(t)

	listener, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	oldBoot := stage5Boot(t)
	if oldBoot == "" {
		t.Fatal("missing original boot ID")
	}

	after := lastEventID(t)
	spawns := armSpawnRecord(t, host)
	shortenIdleTimeout(t)

	deadline := time.Now().Add(time.Minute)

	for {
		events := wakeEvents(t, after)
		if slices.ContainsFunc(events, func(e transitionEvent) bool { return e.Kind == "idle_stop_started" }) {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("no automatic stop")
		}

		time.Sleep(10 * time.Millisecond)
	}

	var dialer net.Dialer

	first, err := dialer.DialContext(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 16)
	for range cap(results) {
		go func() { results <- pingDocker(t.Context(), path) }()
	}

	for range cap(results) {
		if err := <-results; err != nil {
			t.Errorf("surviving Docker request failed: %v", err)
		}
	}

	if afterBoot := stage5Boot(t); afterBoot == "" || afterBoot == oldBoot {
		t.Fatalf("shared wake boot ID %q, original %q", afterBoot, oldBoot)
	}

	now, err := os.Stat(path)
	if err != nil || !os.SameFile(listener, now) {
		t.Fatalf("Docker listener replaced or missing: %v", err)
	}

	requireWakePair(t, after, "wake_ready")

	data, err := io.ReadAll(io.LimitReader(spawns, 128))
	if err != nil {
		t.Fatal(err)
	}

	record, terminated := strings.CutSuffix(string(data), "\n")

	pid, err := strconv.Atoi(record)
	if !terminated || err != nil || pid <= 1 || strconv.Itoa(pid) != record {
		t.Fatalf("expected exactly one newline-terminated VM child PID, got %q", data)
	}

	if current := isolatedVM(t).Pid; current != pid {
		t.Fatalf("spawned PID %d differs from verified running VM PID %d", pid, current)
	}
}

func armSpawnRecord(t *testing.T, host string) *os.File {
	t.Helper()

	dir := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host)

	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("expected a private host state directory at %s: %v", dir, err)
	}

	path := filepath.Join(dir, ".stage5-spawns")

	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDONLY, 0o600)
	if err != nil {
		t.Fatalf("arm VM spawn record: %v", err)
	}

	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}

		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	})

	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() != 0 {
		t.Fatalf("expected an empty private spawn record: %v", err)
	}

	return file
}

func testStage5FailedWake(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	e2eSuite.cli(t, "host", "stop", host, "--json")
	path := dockerSocketPath(t)
	after := lastEventID(t)
	disk := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host, "data.img")

	info, err := os.Stat(disk)
	if err != nil {
		t.Fatal(err)
	}
	// Only change the isolated test host's disk. Refusing real backend I/O must fail the wake.
	if err := os.Chmod(disk, 0); err != nil {
		t.Fatal(err)
	}

	restore := func() {
		if err := os.Chmod(disk, info.Mode().Perm()); err != nil {
			t.Fatalf("restore test disk: %v", err)
		}
	}
	t.Cleanup(restore)

	if err := pingDocker(t.Context(), path); err == nil {
		t.Fatal("Docker reported ready with its data disk inaccessible")
	}

	restore()

	if err := pingDocker(t.Context(), path); err == nil {
		t.Fatal("Docker retried a failed wake during cooldown")
	}

	requireWakePair(t, after, "wake_failed")
	after = lastEventID(t)

	time.Sleep(1100 * time.Millisecond)
	e2eSuite.docker(t, host, "info")
	requireWakePair(t, after, "wake_ready")
}
