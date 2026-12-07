package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const runtimeDirectory = "/run/guest"

func (s *Supervisor) launch(ctx context.Context, bundle []byte) (launchErr error) {
	s.children.mu.Lock()
	s.children.pending = make(map[int]ChildExit)

	s.children.mu.Unlock()
	defer func() { s.children.mu.Lock(); s.children.pending = nil; s.children.mu.Unlock() }()

	if err := os.MkdirAll(runtimeDirectory+"/bundle", 0o700); err != nil {
		return fmt.Errorf("create bundle directory: %w", err)
	}

	if err := os.WriteFile(runtimeDirectory+"/bundle/config.json", bundle, 0o600); err != nil {
		return fmt.Errorf("write bundle: %w", err)
	}

	s.mu.Lock()
	s.containerPossible = true
	s.mu.Unlock()

	defer func() {
		if launchErr == nil {
			return
		}

		cleanupErr := s.command(context.Background(), "delete", "--force", containerID)

		wait, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		launchErr = s.cleanupFailure(wait, launchErr, cleanupErr)
	}()
	// PID 1 remains on initramfs, whose rootfs cannot be the old root of pivot_root.
	if err := s.command(
		ctx,
		"create",
		"--no-pivot",
		"--bundle",
		runtimeDirectory+"/bundle",
		"--pid-file",
		runtimeDirectory+"/pid",
		containerID,
	); err != nil {
		return err
	}

	data, err := os.ReadFile(runtimeDirectory + "/pid")
	if err != nil {
		return fmt.Errorf("read container PID: %w", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return errors.New("invalid container PID")
	}

	s.mu.Lock()
	s.childPID = pid
	s.mu.Unlock()
	s.track(s.children.Watch(pid))

	if err := s.command(ctx, "start", containerID); err != nil {
		return err
	}

	s.mu.Lock()

	s.status.State = stateRunning
	select {
	case <-s.exited:
	default:
		s.status.Workload = stateRunning
	}

	s.mu.Unlock()

	return nil
}

func (s *Supervisor) command(parent context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()

	logPath := runtimeDirectory + "/crun.log"
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return fmt.Errorf("reset crun log: %w", err)
	}

	argv := append([]string{"crun", "--root", runtimeDirectory + "/crun", "--log", logPath}, args...)

	pid, done, err := s.children.Start("/crun", argv, []*os.File{os.Stdin, os.Stdout, os.Stderr})
	if err != nil {
		return err
	}

	var result ChildExit
	select {
	case result = <-done:
	case <-ctx.Done():
		_ = s.children.Kill(pid, unix.SIGKILL)

		<-done

		return fmt.Errorf("crun %s: %w", args[0], ctx.Err())
	}

	if result.Code == 0 && result.Signal == "" {
		return nil
	}

	diagnostic, _ := os.ReadFile(logPath)

	return fmt.Errorf(
		"crun %s: exit %d %s: %s",
		args[0],
		result.Code,
		result.Signal,
		strings.TrimSpace(string(diagnostic)),
	)
}

func (s *Supervisor) stop(ctx context.Context) error {
	return s.stopWithSignal(ctx, func(ctx context.Context, signal string) error {
		args := []string{"kill", containerID, signal}
		if signal == "SIGKILL" {
			args = []string{"kill", "--all", containerID, signal}
		}

		err := s.signalTracked(s.command(ctx, args...), signal)
		// Failed create may leave crun state before publishing a PID to watch.
		s.mu.Lock()
		tracked := s.childTracked
		s.mu.Unlock()

		if !tracked && signal == "SIGKILL" {
			cleanupErr := s.command(ctx, "delete", "--force", containerID)
			return s.cleanupFailure(ctx, err, cleanupErr)
		}

		return err
	})
}

// signalTracked signals the registered child directly when crun cannot.
// Forced cleanup can delete crun state while the child is still alive. PID 1 reaps it, so its PID stays valid.
func (s *Supervisor) signalTracked(crunErr error, signal string) error {
	if crunErr == nil {
		return nil
	}

	s.mu.Lock()
	pid := s.childPID
	s.mu.Unlock()

	if pid == 0 {
		return crunErr
	}

	if err := s.children.Kill(pid, unix.SignalNum(signal)); err != nil {
		return errors.Join(crunErr, err)
	}

	return nil
}
