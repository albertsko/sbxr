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

func (s *Supervisor) launch(ctx context.Context, bundle []byte) error {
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

	started := false

	var done <-chan ChildExit

	defer func() {
		if started {
			return
		}

		_ = s.command(context.Background(), "delete", "--force", "workload")

		if done != nil {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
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
		"workload",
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

	done = s.children.Watch(pid)
	if err := s.command(ctx, "start", "workload"); err != nil {
		return err
	}

	s.mu.Lock()
	s.status.State = stateRunning
	s.status.Workload = stateRunning

	s.mu.Unlock()

	started = true

	go s.recordExit(done)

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
	select {
	case <-s.exited:
		return nil
	default:
	}

	grace, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	signal := s.stopSignal

	var signalErr error
	if strings.HasPrefix(signal, "-") || strings.ContainsAny(signal, " \t\n\x00") {
		signalErr = errors.New("invalid image stop signal")
	} else {
		signalErr = s.command(grace, "kill", "workload", signal)
	}

	select {
	case <-s.exited:
		return nil
	case <-grace.Done():
	}

	force, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()

	killErr := s.command(force, "kill", "--all", "workload", "SIGKILL")
	select {
	case <-s.exited:
		return nil
	case <-force.Done():
		return errors.Join(errors.New("container did not exit after SIGKILL"), signalErr, killErr)
	}
}
