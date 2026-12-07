package workload

import (
	"context"
	"fmt"
	"sync"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

const stateRunning = "running"

// Supervisor keeps one workload disposition for the lifetime of a VM boot.
type Supervisor struct {
	operation   sync.Mutex
	mu          sync.Mutex
	root        string
	children    *Children
	status      proto.Status
	initialized bool
	stopSignal  string
	exited      chan struct{}
}

// New returns an uninitialized workload supervisor.
func New(root string, children *Children) *Supervisor {
	return &Supervisor{
		operation: sync.Mutex{}, mu: sync.Mutex{}, initialized: false, stopSignal: "",
		root:     root,
		children: children,
		exited:   make(chan struct{}),
		status:   proto.Status{State: "starting", Workload: "pending", Reason: "", ExitCode: nil, Signal: ""},
	}
}

// Start initializes this boot exactly once, including empty and failed workloads.
func (s *Supervisor) Start(ctx context.Context, name string, image vm.ImageConfig) proto.Status {
	s.operation.Lock()
	defer s.operation.Unlock()

	if s.initialized {
		return s.Status()
	}

	s.initialized = true

	s.stopSignal = image.StopSignal
	if s.stopSignal == "" {
		s.stopSignal = "SIGTERM"
	}

	if err := Prepare(s.root, name); err != nil {
		return s.failed(err)
	}

	args := append(append([]string{}, image.Entrypoint...), image.Cmd...)
	if len(args) == 0 {
		s.mu.Lock()
		s.status = proto.Status{State: stateRunning, Workload: "none", Reason: "", ExitCode: nil, Signal: ""}
		close(s.exited)
		s.mu.Unlock()

		return s.Status()
	}

	bundle, err := Bundle(s.root, name, image, args)
	if err != nil {
		return s.failed(err)
	}

	if err := s.launch(ctx, bundle); err != nil {
		return s.failed(err)
	}

	return s.Status()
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
	s.status = proto.Status{State: stateRunning, Workload: "failed", Reason: err.Error(), ExitCode: nil, Signal: ""}
	close(s.exited)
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

	if err := s.stop(ctx); err != nil {
		return fmt.Errorf("stop workload: %w", err)
	}

	return nil
}

func (s *Supervisor) recordExit(done <-chan ChildExit) {
	result := <-done

	s.mu.Lock()
	s.status.Workload = "exited"

	s.status.Signal = result.Signal
	if result.Signal == "" {
		s.status.ExitCode = &result.Code
	}

	close(s.exited)
	s.mu.Unlock()
}
