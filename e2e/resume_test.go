package e2e

import (
	"context"
	"debug/buildinfo"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
)

// status and ps must independently agree before sending any process signal.
func isolatedDaemon(t *testing.T) *os.Process {
	t.Helper()

	var status struct {
		PID   int `json:"pid"`
		Hosts []struct {
			Name string `json:"name"`
		} `json:"hosts"`
	}

	out := e2eSuite.cli(t, "daemon", "status", "--json").stdout
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatal(err)
	}

	ownsHost := false
	for _, host := range status.Hosts {
		ownsHost = ownsHost || host.Name == e2eSuite.primaryHost
	}

	if !ownsHost {
		t.Fatal("daemon does not own the isolated suite host")
	}

	return isolatedProcess(t, status.PID, e2eSuite.binary+" __daemon")
}

func isolatedProcess(t *testing.T, pid int, command string) *os.Process {
	t.Helper()

	if pid <= 1 {
		t.Fatalf("invalid isolated process PID %d", pid)
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = process.Release() })

	processes, err := e2eSuite.sbxrProcesses(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	for _, item := range processes {
		if item.pid == pid && item.command == command {
			return process
		}
	}

	t.Fatalf("isolated process identity mismatch for PID %d, want %q", pid, command)

	return nil
}

func isolatedVM(t *testing.T) *os.Process {
	t.Helper()
	path := dockerSocketPath(t)
	runtimeDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	config := filepath.Join(runtimeDir, "vms", e2eSuite.primaryHost, "vm-config.json")

	for _, process := range idleStatus(t).Host.Processes {
		if process.Name == "vm" {
			return isolatedProcess(t, process.PID, e2eSuite.binary+" __vm "+config)
		}
	}

	t.Fatal("isolated host has no live VM worker")

	return nil
}

func requireResumeBuild(t *testing.T) {
	t.Helper()

	if filepath.Base(e2eSuite.binary) != "sbxr" {
		t.Fatalf("refusing to signal unexpected e2e executable: %s", e2eSuite.binary)
	}

	info, err := buildinfo.ReadFile(e2eSuite.binary)
	if err != nil {
		t.Fatalf("read e2e daemon build information: %v", err)
	}

	for _, setting := range info.Settings {
		if setting.Key == "-tags" && slices.Contains(strings.Split(setting.Value, ","), "sbxr_e2e") {
			return
		}
	}

	t.Fatal("refusing to signal a binary without the e2e-only resume build tag")
}

var bootPattern = regexp.MustCompile(
	`^[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}$`,
)

// The production CLI reads its initial window size from stdin, not from LINES or COLUMNS.
func shellCommand(ctx context.Context, host string) *exec.Cmd {
	const launch = `stty rows 24 cols 80 -echo && exec "$SBXR_TEST_SHELL_BINARY" host shell "$SBXR_TEST_SHELL_HOST"`

	return scriptShellCommand(ctx, host, launch)
}

func scriptShellCommand(ctx context.Context, host, launch string) *exec.Cmd {
	args := []string{"-q", os.DevNull, "/bin/sh", "-c", launch}
	if runtime.GOOS == linuxOS {
		// util-linux uses -c for the command and -e to propagate its exit status.
		args = []string{"-q", "-e", "-c", launch, os.DevNull}
	}

	cmd := exec.CommandContext(ctx, "/usr/bin/script", args...)
	cmd.Dir = e2eSuite.repoRoot
	cmd.Env = append(
		slices.Clone(e2eSuite.env),
		"SHELL=/bin/sh",
		"SBXR_TEST_SHELL_BINARY="+e2eSuite.binary,
		"SBXR_TEST_SHELL_HOST="+host,
	)
	cmd.WaitDelay = time.Second

	return cmd
}

// guestClock opens a real guest shell and checks the boot identity before any wall-clock change.
func guestClock(t *testing.T, boot string, offset time.Duration) clockSample {
	t.Helper()
	return guestClockOnStart(t, boot, offset, nil)
}

func guestClockOnStart(t *testing.T, boot string, offset time.Duration, started func()) clockSample {
	t.Helper()

	if !bootPattern.MatchString(boot) {
		t.Fatalf("invalid guest boot identity %q", boot)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	cmd := shellCommand(ctx, e2eSuite.primaryHost)

	output := newClockTranscript()

	cmd.Stdout = output
	cmd.Stderr = output

	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	var waitErr error
	go func() {
		waitErr = cmd.Wait()

		close(done)
	}()

	defer func() {
		cancel()
		<-done

		if t.Failed() {
			t.Logf("guest clock shell exit=%v; transcript tail:\n%s", waitErr, output.tail)
		}
	}()

	if started != nil {
		started()
	}
	// The echoed command contains backslash escapes, never the literal RS/US output delimiters.
	check := fmt.Sprintf(
		"test \"$(cat /proc/sys/kernel/random/boot_id)\" = '%s' && printf '\\036SBXR_READY\\037\\n' || exit 1\n",
		boot,
	)
	if _, err := io.WriteString(input, check); err != nil {
		t.Fatal(err)
	}

	select {
	case <-output.ready:
	case <-done:
		t.Fatal("guest clock shell exited before boot confirmation")
	case <-ctx.Done():
		t.Fatal("guest clock shell timed out waiting for boot confirmation")
	}

	script := ""
	if offset != 0 {
		script += fmt.Sprintf("date -s @%d >/dev/null || exit 1\n", time.Now().Add(offset).Unix())
	}

	script += "printf '\\036SBXR_NS=%s\\037\\n' \"$(date +%s%N)\"\n"
	sent := time.Now()

	if _, err := io.WriteString(input, script); err != nil {
		t.Fatal(err)
	}

	var sample clockSample
	select {
	case sample = <-output.sample:
		sample.sent = sent
	case <-done:
		t.Fatal("guest clock shell exited before timestamp")
	case <-ctx.Done():
		t.Fatal("guest clock shell timed out waiting for timestamp")
	}

	if _, err := io.WriteString(input, "exit\n"); err != nil {
		t.Fatal(err)
	}

	<-done

	if waitErr != nil {
		t.Fatalf("guest clock shell did not exit cleanly: %v", waitErr)
	}

	return sample
}

// Freeze the real VM so no clock acknowledgement can race the queued shell request.
func testQueuedResume(t *testing.T) {
	t.Helper()
	requireResumeBuild(t)

	host := e2eSuite.primaryHost
	boot := guestBootID(t, host)
	vm, daemon := isolatedVM(t), isolatedDaemon(t)
	hostDir := filepath.Join(environmentValue(e2eSuite.env, "XDG_STATE_HOME"), "sbxr", "hosts", host)

	skewed := guestClock(t, boot, -time.Minute)
	if skew := skewed.guest.Sub(skewed.received); (skew + time.Minute).Abs() > 3*time.Second {
		t.Fatalf("guest setup skew %s, want -1m", skew)
	}

	if err := vm.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := vm.Signal(syscall.SIGCONT); err != nil {
			t.Errorf("unfreeze isolated VM: %v", err)
		}
	}()

	reached := armBoundary(t, hostDir, "resume_check", nil)
	if err := daemon.Signal(syscall.SIGUSR2); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for !boundaryReached(t, reached) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not close admission for resume")
		}

		time.Sleep(10 * time.Millisecond)
	}

	after := lastEventID(t)

	sample := guestClockOnStart(t, boot, 0, func() {
		deadline := time.Now().Add(3 * time.Second)
		for !slices.ContainsFunc(wakeEvents(t, after), func(e transitionEvent) bool {
			return e.Kind == "wake_started"
		}) {
			if time.Now().After(deadline) {
				t.Fatal("shell did not join readiness while the VM was frozen")
			}

			time.Sleep(10 * time.Millisecond)
		}

		if err := vm.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
	})
	if bound := max(sample.guest.Sub(sample.sent).Abs(), sample.received.Sub(sample.guest).Abs()); bound > time.Second {
		t.Fatalf("queued shell observed an unsynchronized clock: error bound %s", bound)
	}
}

func testResume(t *testing.T) {
	t.Helper()
	requireResumeBuild(t)

	host := e2eSuite.primaryHost
	e2eSuite.docker(t, host, "pull", e2eSuite.images[busyboxRepository])
	e2eSuite.docker(t, host, "pull", e2eSuite.images[clientRepository])
	boot := guestBootID(t, host)
	nameservers := func() string {
		return e2eSuite.docker(
			t,
			host,
			"run",
			"--rm",
			e2eSuite.images[busyboxRepository],
			"cat",
			"/etc/resolv.conf",
		).stdout
	}
	before := nameservers()

	for _, signal := range []bool{false, true} {
		offset, budget := time.Minute, 15*time.Second
		if signal {
			offset, budget = -time.Minute, 5*time.Second
		}

		vm := isolatedVM(t)
		daemon := isolatedDaemon(t)

		sample := guestClock(t, boot, offset)
		if skew := sample.guest.Sub(sample.received); (skew - offset).Abs() > 3*time.Second {
			t.Fatalf("guest setup skew %s, want %s", skew, offset)
		}

		if err := vm.Signal(syscall.SIGSTOP); err != nil {
			t.Fatalf("pause isolated test VM: %v", err)
		}

		time.Sleep(250 * time.Millisecond)

		if err := vm.Signal(syscall.SIGCONT); err != nil {
			t.Fatalf("resume isolated test VM: %v", err)
		}

		start := time.Now()

		if signal {
			if err := daemon.Signal(syscall.SIGUSR2); err != nil {
				t.Fatal(err)
			}
		}

		for {
			sample = guestClock(t, boot, 0)

			errorBound := max(sample.guest.Sub(sample.sent).Abs(), sample.received.Sub(sample.guest).Abs())
			if sample.received.Sub(start) > budget {
				t.Fatalf("signal=%t: guest clock not verified in %s (error bound %s)", signal, budget, errorBound)
			}

			if errorBound <= time.Second {
				break
			}

			time.Sleep(150 * time.Millisecond)
		}

		if guestBootID(t, host) != boot || nameservers() != before {
			t.Fatal("resume changed the guest boot or resolver configuration")
		}

		probe := runClient(
			t,
			host,
			clientInvocation{
				mode:    testclient.ModeHTTPS,
				address: fixtureAddress(t, e2eSuite.testNetwork.Addresses.HTTPS, allowedName),
				name:    allowedName,
				host:    allowedName,
			},
		)
		if probe.Status != 200 {
			t.Fatalf("post-resume DNS/TLS request returned %d", probe.Status)
		}
	}
}
