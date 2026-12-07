//go:build darwin

package unit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	testInstallOperation          = "install"
	testStartOperation            = "start"
	launchdDeadlineTestTimeout    = 2 * time.Second
	launchdDeadlineCleanupTimeout = 15 * time.Second
)

func TestLaunchdPlistLifetimeSettings(t *testing.T) {
	t.Parallel()

	executable := filepath.Join(t.TempDir(), "sbxr & tools", "bin", "sbxr")
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{
		Executable: executable,
		Home:       t.TempDir(),
		ConfigHome: filepath.Join(t.TempDir(), "config"),
		StateHome:  filepath.Join(t.TempDir(), "state"),
		Label:      "dev.sbxr.test",
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	plist := manager.launchdPlist()
	if err := xml.NewDecoder(bytes.NewReader(plist)).Decode(new(any)); err != nil {
		t.Fatalf("launchd plist is not XML: %v\n%s", err, plist)
	}

	for _, required := range []string{
		"<key>SuccessfulExit</key>\n<false/>",
		"<key>AbandonProcessGroup</key>\n<true/>",
		"<key>ExitTimeOut</key>\n<integer>30</integer>",
		"<key>Umask</key>\n<integer>63</integer>",
		"sbxr &amp; tools/bin/sbxr",
	} {
		if !strings.Contains(string(plist), required) {
			t.Errorf("launchd plist lacks %q:\n%s", required, plist)
		}
	}
}

func TestBootoutDeadline(t *testing.T) {
	t.Parallel()

	label := "dev.sbxr.test." + strings.ToLower(rand.Text())
	root := t.TempDir()
	manager := newLaunchdTestManager(t, root, label)
	plistPath := filepath.Join(root, label+".plist")

	if err := writeUnit(plistPath, launchdDeadlinePlist(label, filepath.Join(root, "agent.log"))); err != nil {
		t.Fatal(err)
	}

	pid := 0

	t.Cleanup(func() {
		cleanupLaunchdDeadlineTest(t, manager, plistPath, pid)
	})

	if err := manager.command(t.Context(), "bootstrap", manager.domain(), plistPath); err != nil {
		t.Fatal(err)
	}

	pid = waitLaunchdPID(t, manager)

	err := manager.bootoutWithTimeout(t.Context(), launchdDeadlineTestTimeout)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bootout error = %v, want context deadline exceeded", err)
	}

	for _, required := range []string{manager.service(), "daemon did not exit"} {
		if !strings.Contains(err.Error(), required) {
			t.Errorf("bootout error lacks %q: %v", required, err)
		}
	}
}

func newLaunchdTestManager(t *testing.T, root, label string) *Manager {
	t.Helper()

	manager, err := New(Options{
		Executable:  testShellExecutable,
		Home:        root,
		ConfigHome:  filepath.Join(root, "config"),
		StateHome:   filepath.Join(root, "state"),
		Label:       label,
		Environment: nil,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	return manager
}

func launchdDeadlinePlist(label, logPath string) []byte {
	var output bytes.Buffer
	output.WriteString(xml.Header)
	output.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" ")
	output.WriteString("\"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	output.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writePlistString(&output, "Label", label)
	output.WriteString("<key>ProgramArguments</key>\n<array>\n")
	writePlistValue(&output, testShellExecutable)
	writePlistValue(&output, "-c")
	writePlistValue(&output, `trap "" TERM; while :; do sleep 1; done`)
	output.WriteString("</array>\n")
	output.WriteString("<key>RunAtLoad</key>\n<true/>\n")
	output.WriteString("<key>ExitTimeOut</key>\n<integer>120</integer>\n")
	writePlistString(&output, "StandardOutPath", logPath)
	writePlistString(&output, "StandardErrorPath", logPath)
	output.WriteString("</dict>\n</plist>\n")

	return output.Bytes()
}

func waitLaunchdPID(t *testing.T, manager *Manager) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		status, err := manager.status(ctx)
		if err == nil && status.Running && launchdShellReady(ctx, status.PID) {
			return status.PID
		}

		select {
		case <-ctx.Done():
			t.Fatalf("wait for launchd service %s to start: %v", manager.service(), ctx.Err())
		case <-ticker.C:
		}
	}
}

func launchdShellReady(ctx context.Context, pid int) bool {
	err := exec.CommandContext(
		ctx,
		"/usr/bin/pgrep",
		"-P",
		strconv.Itoa(pid),
		"-x",
		"sleep",
	).Run()

	return err == nil
}

func cleanupLaunchdDeadlineTest(t *testing.T, manager *Manager, plistPath string, pid int) {
	t.Helper()

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), launchdDeadlineCleanupTimeout)
	defer cancel()

	bootoutErr := manager.command(cleanupCtx, "bootout", manager.service())

	if pid > 0 {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("kill launchd test job PID %d: %v", pid, err)
		}
	}

	if err := waitLaunchdGone(cleanupCtx, manager); err != nil {
		t.Errorf("%v; cleanup bootout: %v", err, bootoutErr)
	}

	if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Errorf("remove launchd test plist: %v", err)
	}
}

func waitLaunchdGone(ctx context.Context, manager *Manager) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	for {
		status, err := manager.status(ctx)
		if err == nil && !status.Loaded {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("launchd service %s remains loaded: %w", manager.service(), ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestUnitStartDoesNotRestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	label := "dev.sbxr.test." + strings.ToLower(rand.Text())
	//nolint:gocritic // Quotes and expansion characters are intentional Unix filename bytes.
	executable := filepath.Join(root, "sbxr space'\"%$tools")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nwhile :; do sleep 1; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{Executable: executable, Home: root, Label: label})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
		defer cancel()

		if err := manager.Uninstall(ctx); err != nil {
			t.Error(err)
		}
	})

	if err := manager.Install(t.Context()); err != nil {
		t.Fatal(err)
	}

	pid := waitLaunchdPID(t, manager)
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	if next := waitLaunchdPID(t, manager); next != pid {
		t.Errorf("start changed native PID from %d to %d", pid, next)
	}

	pid = waitLaunchdPID(t, manager)
	if err := manager.Install(t.Context()); err != nil {
		t.Fatal(err)
	}

	if next := waitLaunchdPID(t, manager); next != pid {
		t.Errorf("install changed native PID from %d to %d", pid, next)
	}

	info, err := os.Stat(manager.logPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("daemon log mode: %v, %v", info, err)
	}

	if err := manager.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	_ = waitLaunchdPID(t, manager)
}

func TestLaunchdManagerUnavailable(t *testing.T) {
	t.Parallel()
	manager := newLaunchdTestManager(t, t.TempDir(), "dev.sbxr.test."+strings.ToLower(rand.Text()))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := manager.Status(ctx); err == nil {
		t.Fatal("canceled native status succeeded")
	}
}

func TestLaunchdStatusFailureClassification(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		code   int
		output string
		absent bool
	}{
		{113, `Bad request.
Could not find service "dev.sbxr.test" in domain for user gui: 501`, true},
		{112, "Could not find domain for user gui: 999999999", false},
		{1, "Operation not permitted", false},
		{113, "Unexpected manager failure", false},
	} {
		err := exec.CommandContext(t.Context(), testShellExecutable, "-c", "exit "+strconv.Itoa(test.code)).Run()
		if got := launchdServiceAbsent([]byte(test.output), err); got != test.absent {
			t.Errorf("classify exit %d %q = %t, want %t", test.code, test.output, got, test.absent)
		}
	}
}

func TestLaunchdReinstallChangedConfiguration(t *testing.T) {
	t.Parallel()

	for _, running := range []bool{false, true} {
		for _, change := range []string{"executable", "environment"} {
			t.Run(fmt.Sprintf("%s/running-%t", change, running), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				label := "dev.sbxr.test." + strings.ToLower(rand.Text())
				first := filepath.Join(root, "first")

				second := filepath.Join(root, "second")
				for path, name := range map[string]string{first: "first", second: "second"} {
					script := "#!/bin/sh\nprintf '" + name + ":%s\\n' \"$MODE\"\n"
					if running {
						script += "while :; do sleep 1; done\n"
					}

					if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
						t.Fatal(err)
					}
				}

				manager, err := New(
					Options{
						Executable:  first,
						Home:        root,
						Label:       label,
						Environment: map[string]string{"MODE": testOldExecutable},
					},
				)
				if err != nil {
					t.Fatal(err)
				}

				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
					defer cancel()

					if err := manager.Uninstall(ctx); err != nil {
						t.Error(err)
					}
				})

				if err := manager.Install(t.Context()); err != nil {
					t.Fatal(err)
				}

				waitLaunchdLog(t, manager, "first:old")

				deadline := time.Now().Add(5 * time.Second)

				var before Status
				for {
					before, err = manager.Status(t.Context())
					if err != nil {
						t.Fatal(err)
					}

					if before.Running == running {
						break
					}

					if time.Now().After(deadline) {
						t.Fatal("job did not reach expected state")
					}

					time.Sleep(10 * time.Millisecond)
				}

				want := "first:new"

				if change == "executable" {
					manager.executable = second
					want = "second:old"
				} else {
					manager.environment["MODE"] = testNewExecutable
				}

				for range 2 {
					err = manager.Install(t.Context())
					if running {
						if !errors.Is(err, ErrReloadRequired) {
							t.Errorf("changed running install = %v, want reload notice", err)
						}

						after, err := manager.Status(t.Context())
						if err != nil || after.PID != before.PID {
							t.Fatalf("live job changed: %+v, %v; before %+v", after, err, before)
						}

						continue
					}

					if err != nil {
						t.Fatal(err)
					}

					waitLaunchdLog(t, manager, want)
				}
			})
		}
	}
}

func waitLaunchdLog(t *testing.T, manager *Manager, want string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		data, err := os.ReadFile(manager.logPath())
		if err == nil && strings.Contains(string(data), want) {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("daemon log = %q, %v; want %q", data, err, want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnitMutationsSerialize(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	label := "dev.sbxr.test." + strings.ToLower(rand.Text())
	first := filepath.Join(root, "first")
	next := filepath.Join(root, "next")

	if err := os.WriteFile(first, []byte("#!/bin/sh\nprintf 'old\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		next,
		[]byte("#!/bin/sh\nprintf 'started\\n'\nwhile :; do sleep 1; done\n"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{Executable: first, Home: root, Label: label})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 15*time.Second)
		defer cancel()

		if err := manager.Uninstall(ctx); err != nil {
			t.Error(err)
		}
	})

	if err := manager.Install(t.Context()); err != nil {
		t.Fatal(err)
	}

	waitLaunchdLog(t, manager, "old")

	deadline := time.Now().Add(5 * time.Second)

	for {
		state, err := manager.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if !state.Running {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("old unit did not stop")
		}

		time.Sleep(10 * time.Millisecond)
	}

	manager.executable = next

	lockPath := filepath.Join(manager.home, "Library", "LaunchAgents", ".sbxr-locks", manager.label+".lock")
	for _, operation := range []string{testInstallOperation, testStartOperation, "uninstall"} {
		lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}

		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			_ = lock.Close()

			t.Fatal(err)
		}

		t.Cleanup(func() { _ = lock.Close() })

		before, err := os.ReadFile(manager.Path())
		if err != nil {
			t.Fatal(err)
		}

		workers := 1
		if operation != "uninstall" {
			workers = 2
		}

		completions := make([]<-chan error, 0, workers)

		outputs := make([]*bytes.Buffer, 0, workers)
		for index := range workers {
			ready := filepath.Join(root, fmt.Sprintf("%s-%d-ready", operation, index))
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUnitMutationProcess$")

			childOperation := operation
			if operation == testStartOperation && index == 1 {
				childOperation = testInstallOperation
			}

			child.Env = append(
				os.Environ(),
				"SBXR_TEST_UNIT_ROOT="+root,
				"SBXR_TEST_UNIT_LABEL="+label,
				"SBXR_TEST_UNIT_EXECUTABLE="+next,
				"SBXR_TEST_UNIT_OPERATION="+childOperation,
				"SBXR_TEST_UNIT_READY="+ready,
			)
			output := new(bytes.Buffer)

			child.Stdout, child.Stderr = output, output
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}

			t.Cleanup(func() { _ = child.Process.Kill() })

			done := make(chan error, 1)
			go func() { done <- child.Wait() }()

			completions = append(completions, done)
			outputs = append(outputs, output)
			until := time.Now().Add(5 * time.Second)

			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}

				if time.Now().After(until) {
					t.Fatal("mutation child did not reach operation")
				}

				time.Sleep(10 * time.Millisecond)
			}
		}

		for index, done := range completions {
			select {
			case err := <-done:
				t.Fatalf(
					"%s completed while another process held the lock: %v: %s",
					operation,
					err,
					outputs[index].String(),
				)
			case <-time.After(150 * time.Millisecond):
			}
		}

		after, err := os.ReadFile(manager.Path())
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("%s changed unit while locked: %v", operation, err)
		}

		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}

		for index, done := range completions {
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s child: %v: %s", operation, err, outputs[index].String())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("mutation child did not finish after lock release")
			}
		}

		if operation == testInstallOperation {
			_ = waitLaunchdPID(t, manager)
			waitLaunchdLog(t, manager, "started\n")

			data, err := os.ReadFile(manager.logPath())
			if err != nil || strings.Count(string(data), "started\n") != 1 {
				t.Fatalf("overlapping installs restarted replacement: %q, %v", data, err)
			}
		}
	}

	info, err := os.Stat(lockPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private mutation lock: %v, %v", info, err)
	}

	state, err := manager.Status(t.Context())
	if err != nil || state.Loaded || state.Installed {
		t.Fatalf("uninstall did not remove unit: %+v, %v", state, err)
	}
}

func TestUnitMutationProcess(t *testing.T) {
	t.Parallel()

	root := os.Getenv("SBXR_TEST_UNIT_ROOT")
	if root == "" {
		return
	}

	manager, err := New(
		Options{
			Executable: os.Getenv("SBXR_TEST_UNIT_EXECUTABLE"),
			Home:       root,
			Label:      os.Getenv("SBXR_TEST_UNIT_LABEL"),
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(os.Getenv("SBXR_TEST_UNIT_READY"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	switch os.Getenv("SBXR_TEST_UNIT_OPERATION") {
	case testInstallOperation:
		err = manager.Install(t.Context())
	case testStartOperation:
		manager.stateHome = filepath.Join(root, "another-state")
		err = manager.Start(t.Context())
	default:
		err = manager.Uninstall(t.Context())
	}

	if err != nil {
		t.Fatal(err)
	}
}

func TestUnitMutationLockHonorsContext(t *testing.T) {
	t.Parallel()
	manager := newLaunchdTestManager(t, t.TempDir(), "dev.sbxr.test."+strings.ToLower(rand.Text()))

	root := filepath.Join(manager.home, "Library", "LaunchAgents", ".sbxr-locks")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	lock, err := os.OpenFile(filepath.Join(root, manager.label+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	for _, operation := range []func(context.Context) error{manager.Install, manager.Uninstall, manager.Start} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		err := operation(ctx)

		cancel()

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting mutation = %v, want deadline", err)
		}
	}

	if _, err := os.Stat(manager.Path()); !os.IsNotExist(err) {
		t.Fatalf("canceled operation wrote unit: %v", err)
	}
}
