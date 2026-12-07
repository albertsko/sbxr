package workload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	stateRunning = "running"
	stateFailed  = "failed"
)

// Supervisor keeps one workload disposition for the lifetime of a VM boot.
type Supervisor struct {
	operation         sync.Mutex
	mu                sync.Mutex
	root              string
	trustRun          string
	rootsFile         string
	initializationErr error
	name              string
	image             vm.ImageConfig
	execs             map[*Execution]struct{}
	owners            execOwners
	children          *Children
	status            proto.Status
	initialized       bool
	stopSignal        string
	exited            chan struct{}
	exitOnce          sync.Once
	containerPossible bool
	childTracked      bool
	childPID          int
	childRegistration <-chan ChildExit
}

// New returns an uninitialized workload supervisor.
func New(root string, children *Children) *Supervisor {
	return &Supervisor{
		operation:         sync.Mutex{},
		mu:                sync.Mutex{},
		initialized:       false,
		stopSignal:        "",
		exitOnce:          sync.Once{},
		containerPossible: false,
		childTracked:      false,
		childPID:          0,
		childRegistration: nil,
		root:              root,
		trustRun:          trustDirectory,
		rootsFile:         "/mozilla.pem",
		initializationErr: nil,
		name:              "",
		image:             vm.ImageConfig{},
		execs:             make(map[*Execution]struct{}),
		owners:            execOwners{mu: sync.Mutex{}, ids: make(map[string]struct{})},
		children:          children,
		exited:            make(chan struct{}),
		status: proto.Status{
			State:       "starting",
			Workload:    "pending",
			Reason:      "",
			ExitCode:    nil,
			Signal:      "",
			DockerError: "",
		},
	}
}

// Start initializes this boot exactly once, including empty and failed workloads.
func (s *Supervisor) Start(ctx context.Context, name string, image vm.ImageConfig, caPEM []byte) (proto.Status, error) {
	s.operation.Lock()
	defer s.operation.Unlock()

	if s.initialized || s.Status().State == "stopping" {
		return s.Status(), s.initializationErr
	}

	s.initialized = true

	s.name = name
	if caPEM != nil {
		err := prepareTrustFrom(s.root, s.trustRun, caPEM, func() ([]byte, error) {
			data, err := os.ReadFile(s.rootsFile)
			if err != nil {
				return nil, fmt.Errorf("read Mozilla roots: %w", err)
			}

			return data, nil
		})
		if err != nil {
			s.initializationErr = fmt.Errorf("prepare guest trust: %w", err)
			s.mu.Lock()
			s.status.State = stateFailed
			s.status.Workload = stateFailed
			s.status.Reason = s.initializationErr.Error()
			s.exitOnce.Do(func() { close(s.exited) })
			s.mu.Unlock()

			return s.Status(), s.initializationErr
		}

		image.Env = trustEnv(image.Env)
	}

	s.image = image

	s.stopSignal = image.StopSignal
	if s.stopSignal == "" {
		s.stopSignal = "SIGTERM"
	}

	if err := Prepare(s.root, name); err != nil {
		return s.failed(err), nil
	}

	args := append(append([]string{}, image.Entrypoint...), image.Cmd...)
	if len(args) == 0 {
		s.mu.Lock()
		s.status = proto.Status{
			State:       stateRunning,
			Workload:    "none",
			Reason:      "",
			ExitCode:    nil,
			Signal:      "",
			DockerError: "",
		}
		s.exitOnce.Do(func() { close(s.exited) })
		s.mu.Unlock()

		return s.Status(), nil
	}

	bundle, err := Bundle(s.root, name, image, args)
	if err != nil {
		return s.failed(err), nil
	}

	if err := s.launch(ctx, bundle); err != nil {
		return s.failed(err), nil
	}

	return s.Status(), nil
}

// Status returns a snapshot that callers may retain.
func (s *Supervisor) Status() proto.Status {
	s.mu.Lock()
	defer s.mu.Unlock()

	status := s.status
	if status.ExitCode != nil {
		value := *status.ExitCode
		status.ExitCode = &value
	}

	return status
}

func (s *Supervisor) failed(err error) proto.Status {
	s.mu.Lock()

	s.status = proto.Status{
		State:       stateRunning,
		Workload:    stateFailed,
		Reason:      err.Error(),
		ExitCode:    nil,
		Signal:      "",
		DockerError: "",
	}
	if !s.containerPossible {
		s.exitOnce.Do(func() { close(s.exited) })
	}
	s.mu.Unlock()

	return s.Status()
}

// Stop terminates and reaps the workload before the boot layer unmounts the disk.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.operation.Lock()
	defer s.operation.Unlock()

	s.mu.Lock()
	s.status.State = "stopping"
	s.mu.Unlock()

	if !s.initialized {
		return nil
	}

	wait, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	workloadErr := s.stop(wait)

	execErr := s.stopExec(wait)
	if err := errors.Join(workloadErr, execErr); err != nil {
		return fmt.Errorf("stop workload: %w", err)
	}

	return nil
}

func (s *Supervisor) recordExit(done <-chan ChildExit) {
	result := <-done

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.status.Workload != stateFailed {
		s.status.Workload = "exited"

		s.status.Signal = result.Signal
		if result.Signal == "" {
			s.status.ExitCode = &result.Code
		}
	}

	s.exitOnce.Do(func() { close(s.exited) })
}

func (s *Supervisor) track(done <-chan ChildExit) {
	s.mu.Lock()
	s.containerPossible = true
	s.childTracked = true
	s.childRegistration = done

	s.mu.Unlock()
	go s.recordExit(done)
}

func (s *Supervisor) cleanupFailure(ctx context.Context, launchErr, cleanupErr error) error {
	if cleanupErr != nil {
		return errors.Join(launchErr, fmt.Errorf("cleanup container: %w", cleanupErr))
	}

	s.mu.Lock()

	tracked := s.childTracked
	if !tracked {
		s.containerPossible = false
		s.exitOnce.Do(func() { close(s.exited) })
	}
	s.mu.Unlock()

	select {
	case <-s.exited:
		return launchErr
	case <-ctx.Done():
		return errors.Join(launchErr, fmt.Errorf("wait for failed container cleanup: %w", ctx.Err()))
	}
}

func (s *Supervisor) stopWithSignal(ctx context.Context, send func(context.Context, string) error) error {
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
		signalErr = send(grace, signal)
	}

	if signalErr != nil {
		signalErr = send(grace, "SIGTERM")
	}

	if signalErr == nil {
		select {
		case <-s.exited:
			return nil
		case <-grace.Done():
		}
	}

	force, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()

	killErr := send(force, "SIGKILL")
	select {
	case <-s.exited:
		return nil
	case <-force.Done():
		return errors.Join(errors.New("container did not exit after SIGKILL"), signalErr, killErr)
	}
}

// Children returns the VM's shared wait owner for guest helpers.
func (s *Supervisor) Children() *Children { return s.children }
