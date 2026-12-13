package guest

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

func TestLaunchAndStop(t *testing.T) {
	t.Parallel()

	var s supervisor

	logger := log.New(io.Discard, "", 0)
	dir := t.TempDir()
	script := `trap 'echo stopped > result; exit' USR1
printf '%s:%s' "$VALUE" "$1" > started
while :; do sleep 0.1; done`

	req := proto.Request{
		Op:         proto.OpLaunch,
		Args:       []string{"sh", "-c", script, "sh", "$VALUE *"},
		WorkingDir: dir,
		Env:        []string{"VALUE=literal", "PATH=/bin:/usr/bin"},
		StopSignal: "SIGUSR1",
	}
	if err := s.launch(req, logger); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { s.stop(time.Second, logger) })

	if err := s.launch(req, logger); err == nil {
		t.Fatal("duplicate launch succeeded")
	}

	deadline := time.Now().Add(3 * time.Second)

	for {
		got, err := os.ReadFile(filepath.Join(dir, "started"))
		if err == nil && string(got) == "literal:$VALUE *" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("workload output %q: %v", got, err)
		}

		time.Sleep(10 * time.Millisecond)
	}

	res := s.execute(t.Context(), proto.Request{Op: proto.OpExec, Args: []string{"sh", "-c", `printf %s "$VALUE"; cat started`}})
	if res.Error != "" || string(res.Stdout) != "literalliteral:$VALUE *" {
		t.Fatalf("exec defaults: %+v", res)
	}

	s.stop(2*time.Second, logger)

	got, err := os.ReadFile(filepath.Join(dir, "result"))
	if err != nil || string(got) != "stopped\n" {
		t.Fatalf("stop signal: %q, %v", got, err)
	}

	checkRepair(t, &s)
}

func checkRepair(t *testing.T, s *supervisor) {
	t.Helper()

	res := s.execute(t.Context(), proto.Request{Op: proto.OpExec, Args: []string{"/bin/pwd"}})
	if res.Error != "" || strings.TrimSpace(string(res.Stdout)) != "/" {
		t.Fatalf("repair exec: %+v", res)
	}
}

func TestLaunchFailureAndNoCommand(t *testing.T) {
	t.Parallel()

	var s supervisor

	logger := log.New(io.Discard, "", 0)

	req := proto.Request{Op: proto.OpLaunch, Env: []string{"PATH=/no-such-directory"}, WorkingDir: t.TempDir()}
	if err := s.launch(req, logger); err != nil {
		t.Fatal(err)
	}

	res := s.execute(t.Context(), proto.Request{Op: proto.OpExec, Args: []string{"pwd"}})
	if res.Error == "" {
		t.Fatal("used supervisor PATH instead of image PATH")
	}

	req.Args = []string{"missing"}
	if err := s.launch(req, logger); err == nil {
		t.Fatal("launch succeeded for missing executable")
	}

	checkRepair(t, &s)
}

func TestStopEscalates(t *testing.T) {
	t.Parallel()

	var s supervisor

	logger := log.New(io.Discard, "", 0)

	req := proto.Request{Args: []string{"/bin/sleep", "30"}, StopSignal: "SIGSTOP"}
	if err := s.launch(req, logger); err != nil {
		t.Fatal(err)
	}

	s.mu.Lock()
	w := s.work
	s.mu.Unlock()

	s.stop(10*time.Millisecond, logger)

	select {
	case <-w.done:
		checkRepair(t, &s)
	case <-time.After(2 * time.Second):
		_ = w.process.Kill()

		t.Fatal("workload survived forced stop")
	}
}

func TestProcessSettings(t *testing.T) {
	t.Parallel()

	cred, err := credentials("1234567:7654321")
	if err != nil || cred.Uid != 1234567 || cred.Gid != 7654321 {
		t.Fatalf("numeric credentials: %+v, %v", cred, err)
	}

	cred, err = credentials("root:0")
	if err != nil || cred.Uid != 0 || cred.Gid != 0 {
		t.Fatalf("named credentials: %+v, %v", cred, err)
	}

	for name, want := range map[string]syscall.Signal{"": syscall.SIGTERM, "SIGRTMIN+3": 37, "15": 15, "INT": syscall.SIGINT} {
		if sig, err := stopSignal(name); err != nil || sig != want {
			t.Errorf("signal %q = %d, %v", name, sig, err)
		}
	}

	if _, err := stopSignal("unknown"); err == nil {
		t.Fatal("accepted invalid stop signal")
	}
}
