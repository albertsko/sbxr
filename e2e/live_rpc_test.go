package e2e

import (
	"strings"
	"syscall"
	"testing"
	"time"
)

func testLiveRPC(t *testing.T) {
	t.Helper()

	const (
		name    = "sbxr-doctor"
		timeout = time.Second
	)

	host := e2eSuite.primaryHost
	id := strings.TrimSpace(
		e2eSuite.docker(
			t,
			host,
			"run",
			"-d",
			"--name",
			name,
			e2eSuite.images[busyboxRepository],
			"sleep",
			"180",
		).stdout,
	)
	doctorContainerResult(t, host, id)
	setSuiteIdleTimeout(t, timeout)
	boot := idleBoot(t)

	vm := isolatedVM(t)
	if err := vm.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	frozen := true
	defer func() {
		if frozen {
			if err := vm.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("resume isolated VM in cleanup: %v", err)
			}
		}
	}()

	deadline := time.Now().Add(10 * time.Second)
	for status := idleStatus(t); status.Host.Idle.Phase != "unknown"; status = idleStatus(t) {
		if time.Now().After(deadline) {
			t.Fatalf("unavailable agent did not invalidate the observation: %+v", status.Host)
		}

		time.Sleep(100 * time.Millisecond)
	}

	if boot == "" || idleBoot(t) != boot {
		t.Fatal("guest boot changed while observer was unavailable")
	}

	// Doctor reads the real guest trust report. A standard request expires after five seconds.
	done := make(chan error, 1)

	go func() {
		_, err := e2eSuite.execute(
			t.Context(),
			10*time.Second,
			nil,
			e2eSuite.binary,
			"doctor",
			"--container",
			id,
			"--host",
			host,
			"--json",
		)
		done <- err
	}()

	requireHeldFor(t, timeout, "host_rpc")

	if err := vm.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}

	frozen = false

	if err := <-done; err != nil {
		t.Fatalf("live trust report did not finish after resume: %v", err)
	}

	released := time.Now()

	e2eSuite.docker(t, host, "rm", "-f", name)
	waitOffAfter(t, released, timeout)
}
