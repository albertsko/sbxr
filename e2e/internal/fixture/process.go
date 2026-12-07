package fixture

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
)

// ProcessIdentity binds a PID to its owner, start time, and executable invocation.
type ProcessIdentity struct {
	PID    int
	Record string
}

// Runtime returns this fixture's private application runtime directory.
func (vm VM) Runtime(t *testing.T) string {
	t.Helper()

	values := make(map[string]string)

	for _, item := range vm.Env {
		key, value, _ := strings.Cut(item, "=")
		values[key] = value
	}

	dirs, err := paths.ResolveEnvironment(
		values["HOME"],
		func(key string) (string, bool) { value, ok := values[key]; return value, ok },
	)
	if err != nil {
		t.Fatal(err)
	}

	return dirs.Runtime
}

// HostProcess discovers the VM owner through kernel-authenticated peer credentials.
func (vm VM) HostProcess(t *testing.T, name string) ProcessIdentity {
	t.Helper()

	conn, err := net.DialUnix(
		"unix",
		nil,
		&net.UnixAddr{Name: filepath.Join(vm.Runtime(t), "vms", name, "ctl.sock"), Net: "unix"},
	)
	if err != nil {
		t.Fatal(err)
	}

	peer, err := unixpeer.Credentials(conn)
	_ = conn.Close()

	if err != nil {
		t.Fatal(err)
	}

	if int64(peer.UID) != int64(os.Getuid()) || peer.PID <= 0 {
		t.Fatalf("unexpected VM host peer: %+v", peer)
	}

	identity, err := readProcess(t.Context(), peer.PID)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(identity.Record, "__vm-host "+name) {
		t.Fatalf("unexpected VM host: %+v", identity)
	}

	return identity
}

// ChildProcess waits for the owned host's native VM child.
func (vm VM) ChildProcess(t *testing.T, name string) ProcessIdentity {
	t.Helper()
	parent := vm.HostProcess(t, name)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// #nosec G204 -- The parent PID comes from the authenticated VM control peer.
		output, err := exec.CommandContext(t.Context(), "pgrep", "-P", strconv.Itoa(parent.PID)).Output()
		if err != nil {
			time.Sleep(time.Millisecond)
			continue
		}

		pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
		if err != nil {
			t.Fatal(err)
		}

		child, err := readProcess(t.Context(), pid)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(child.Record, "__vm ") {
			t.Fatalf("unexpected VM child: %+v", child)
		}

		if same, err := parent.Matches(t.Context()); err != nil || !same {
			t.Fatalf("VM host changed during child lookup: %v", err)
		}

		return child
	}

	t.Fatal("owned VM host did not launch its native child")

	return ProcessIdentity{}
}

func readProcess(ctx context.Context, pid int) (ProcessIdentity, error) {
	// #nosec G204 -- ps receives a numeric PID as a separate argument and only inspects ownership.
	output, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "uid=,lstart=,command=").Output()
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("read process %d: %w", pid, err)
	}

	fields := strings.Fields(string(output))
	if len(fields) == 0 || fields[0] != strconv.Itoa(os.Getuid()) {
		return ProcessIdentity{}, fmt.Errorf("process %d is not owned by this user", pid)
	}

	return ProcessIdentity{PID: pid, Record: string(output)}, nil
}

// Matches checks that the original owned process still occupies this PID.
func (p ProcessIdentity) Matches(ctx context.Context) (bool, error) {
	current, err := readProcess(ctx, p.PID)
	if _, gone := errors.AsType[*exec.ExitError](err); gone {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return current == p, nil
}

// Signal revalidates ownership and identity immediately before sending a signal.
func (p ProcessIdentity) Signal(ctx context.Context, signal syscall.Signal) error {
	same, err := p.Matches(ctx)
	if err != nil {
		return err
	}

	if !same {
		return fmt.Errorf("process %d no longer has the recorded identity", p.PID)
	}

	if err := syscall.Kill(p.PID, signal); err != nil {
		return fmt.Errorf("signal owned process %d: %w", p.PID, err)
	}

	return nil
}
