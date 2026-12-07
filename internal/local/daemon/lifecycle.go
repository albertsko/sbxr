package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

const vmNameKey = "name"

type server struct {
	store     vmstore.Store
	version   string
	logger    *slog.Logger
	mu        sync.Mutex
	closed    bool
	closing   chan struct{}
	detach    chan struct{}
	jobs      map[string]*startJob
	slots     chan struct{}
	responses sync.WaitGroup
}
type startJob struct {
	done   chan struct{}
	cancel context.CancelFunc
}

func newServer(store vmstore.Store, version string, logger *slog.Logger) *server {
	return &server{
		store:     store,
		version:   version,
		logger:    logger,
		mu:        sync.Mutex{},
		closed:    false,
		closing:   make(chan struct{}),
		detach:    make(chan struct{}),
		jobs:      make(map[string]*startJob),
		slots:     make(chan struct{}, 4),
		responses: sync.WaitGroup{},
	}
}

func (s *server) closeAdmission() map[string]*startJob {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.closed {
		s.closed = true
		close(s.closing)
	}

	jobs := make(map[string]*startJob, len(s.jobs))
	maps.Copy(jobs, s.jobs)

	return jobs
}

func (s *server) start(ctx context.Context, name string, ports *[]vm.Port) (proto.Status, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 75*time.Second)
	defer cancel()

	select {
	case s.slots <- struct{}{}:
	case <-s.closing:
		return proto.Status{}, errClosing
	case <-ctx.Done():
		return proto.Status{}, fmt.Errorf("wait for start admission: %w", ctx.Err())
	}

	defer func() { <-s.slots }()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return proto.Status{}, errClosing
	}

	if _, ok := s.jobs[name]; ok {
		s.mu.Unlock()
		return proto.Status{}, vmstore.ErrBusy
	}

	job := &startJob{done: make(chan struct{}), cancel: cancel}
	s.jobs[name] = job

	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.jobs, name); close(job.done); s.mu.Unlock() }()

	status, err := vmrun.Start(ctx, s.store, name, ports)
	if err != nil {
		return status, fmt.Errorf("start VM: %w", err)
	}

	return status, nil
}

var errClosing = errors.New("daemon is shutting down")

func (s *server) shutdown(jobs map[string]*startJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 28*time.Second)
	defer cancel()

	grace, finishGrace := context.WithTimeout(ctx, 25*time.Second)
	defer finishGrace()

	names, err := s.store.Names()
	if err != nil {
		s.logger.Error("shutdown inventory failed", logging.Err(err))
	}

	dirs, err := os.ReadDir(filepath.Join(s.store.Run, "vms"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logger.Error("shutdown runtime inventory failed", logging.Err(err))
	}

	targets := make(map[string]*startJob)
	for _, name := range names {
		targets[name] = nil
	}

	for _, dir := range dirs {
		if dir.IsDir() && paths.ValidateVMName(dir.Name()) == nil {
			targets[dir.Name()] = nil
		}
	}

	maps.Copy(targets, jobs)

	var workers sync.WaitGroup
	for name, job := range targets {
		workers.Go(func() {
			err := s.stopPending(grace, name, job)
			if err == nil {
				return
			}

			s.logger.Error("graceful VM stop failed", slog.String(vmNameKey, name), logging.Err(err))

			<-grace.Done()

			if job != nil {
				job.cancel()
			}

			s.logger.Warn("forcing VM stop", slog.String(vmNameKey, name))

			if err := vmrun.Stop(ctx, s.store, name, true); err != nil {
				s.logger.Error("incomplete VM shutdown", slog.String(vmNameKey, name), logging.Err(err))
			}

			if job != nil {
				select {
				case <-job.done:
				case <-ctx.Done():
					s.logger.Error("start cleanup incomplete", slog.String(vmNameKey, name))
				}
			}
		})
	}

	done := make(chan struct{})

	go func() { workers.Wait(); s.responses.Wait(); close(done) }()

	select {
	case <-done:
	case <-ctx.Done():
		s.logger.Error("daemon shutdown deadline exceeded")
	}
}

func (s *server) stopPending(ctx context.Context, name string, job *startJob) error {
	for {
		err := vmrun.Stop(ctx, s.store, name, false)
		if job == nil {
			if err != nil {
				return fmt.Errorf("stop VM: %w", err)
			}

			return nil
		}

		select {
		case <-job.done:
			// Probe again after completion, since the first stop may precede the host's socket.
			job = nil
			continue
		default:
		}

		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("stop pending VM: %w", ctx.Err())
		case <-job.done:
			timer.Stop()

			job = nil
		case <-timer.C:
		}
	}
}

func (s *server) autostart() {
	names, err := s.store.Names()
	if err != nil {
		s.logger.Error("autostart inventory failed", logging.Err(err))
		return
	}

	queue := make(chan string)

	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			for name := range queue {
				select {
				case <-s.closing:
					return
				default:
				}

				s.autostartOne(name)
			}
		})
	}

	for _, name := range names {
		select {
		case queue <- name:
		case <-s.closing:
			close(queue)
			workers.Wait()

			return
		}
	}

	close(queue)
	workers.Wait()
}

func (s *server) autostartOne(name string) {
	config, err := s.store.Read(name)
	if err != nil {
		s.logger.Error("autostart config failed", slog.String(vmNameKey, name), logging.Err(err))
		return
	}

	if !config.Autostart {
		return
	}

	status, err := vmrun.Status(context.Background(), s.store, name)
	if err != nil {
		s.logger.Error("autostart status failed", slog.String(vmNameKey, name), logging.Err(err))
		return
	}

	if status.State != "stopped" {
		return
	}

	if _, err := s.start(context.Background(), name, nil); err != nil && !errors.Is(err, errClosing) {
		s.logger.Error("autostart failed", slog.String(vmNameKey, name), logging.Err(err))
	}
}
