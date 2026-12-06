// Package daemon owns the per-user control socket and host VM supervisors.
package daemon

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/layout"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	daemonSocketName      = "daemon.sock"
	daemonLockName        = "daemon.lock"
	defaultReloadInterval = time.Second
	defaultRestartBackoff = time.Second
	defaultStopTimeout    = 30 * time.Second
)

// Options configures one per-user daemon.
type Options struct {
	Dirs           paths.Dirs
	Executable     string
	Version        string
	Image          layout.Paths
	Guest          func(context.Context) (guestdist.Payload, error)
	Logger         *slog.Logger
	Hooks          Hooks
	ReloadInterval time.Duration
	RestartBackoff time.Duration
	StopTimeout    time.Duration
}

// Daemon is one per-user JSON-RPC server and supervisor registry.
type Daemon struct {
	dirs       paths.Dirs
	executable string
	version    string
	image      layout.Paths
	guest      func(context.Context) (guestdist.Payload, error)
	logger     *slog.Logger
	hooks      Hooks
	vms        state.VMs

	reloadInterval time.Duration
	restartBackoff time.Duration
	stopTimeout    time.Duration
	started        time.Time
	ownerUID       uint32
	loopback       []netip.Addr
	localAddresses []netip.Addr
	audit          *audit.Log
	dns            *effectiveDNS
	upstreamRoots  *x509.CertPool

	// reloadMu makes each reload read and apply config as one step, so an older read never replaces a newer one.
	reloadMu sync.Mutex
	// reloadLoaded runs after a reload reads a host config and before it applies it, so tests can order reloads.
	reloadLoaded atomic.Pointer[func()]

	hostInitMu sync.Mutex
	mu         sync.Mutex
	hosts      map[string]*host
	networks   map[*networkRuntime]struct{}
	shells     map[string]*shellSession
	serving    bool
	stopping   bool
	stop       chan struct{}
}

// New validates options and returns a daemon that has not started serving.
func New(opts Options) (*Daemon, error) {
	if opts.Logger == nil {
		return nil, errors.New("daemon logger is required")
	}

	if opts.Executable == "" || !filepath.IsAbs(opts.Executable) {
		return nil, fmt.Errorf("daemon executable must be absolute: %q", opts.Executable)
	}

	resolvedExecutable, err := filepath.EvalSymlinks(opts.Executable)
	if err != nil {
		return nil, fmt.Errorf("resolve daemon executable: %w", err)
	}

	if opts.ReloadInterval == 0 {
		opts.ReloadInterval = defaultReloadInterval
	}

	if opts.ReloadInterval < 0 {
		return nil, errors.New("daemon reload interval must be positive")
	}

	if opts.RestartBackoff == 0 {
		opts.RestartBackoff = defaultRestartBackoff
	}

	if opts.RestartBackoff < 0 {
		return nil, errors.New("daemon restart backoff must be positive")
	}

	if opts.StopTimeout == 0 {
		opts.StopTimeout = defaultStopTimeout
	}

	if opts.StopTimeout < 0 {
		return nil, errors.New("daemon stop timeout must be positive")
	}

	if opts.Dirs.Config == "" || opts.Dirs.State == "" || opts.Dirs.Runtime == "" {
		return nil, errors.New("daemon config, state, and runtime directories are required")
	}

	loopbackAddresses, localAddresses, err := physicalHostAddresses()
	if err != nil {
		return nil, err
	}

	uid := os.Getuid()
	if uid < 0 || uint64(uid) > math.MaxUint32 {
		return nil, fmt.Errorf("daemon UID %d does not fit uint32", uid)
	}

	upstreamRoots, err := loadUpstreamRoots()
	if err != nil {
		return nil, err
	}

	return &Daemon{
		dirs:           opts.Dirs,
		executable:     resolvedExecutable,
		version:        opts.Version,
		image:          opts.Image,
		guest:          opts.Guest,
		logger:         opts.Logger,
		hooks:          opts.Hooks.withDefaults(),
		vms:            state.NewVMs(opts.Dirs.State),
		reloadInterval: opts.ReloadInterval,
		restartBackoff: opts.RestartBackoff,
		stopTimeout:    opts.StopTimeout,
		started:        time.Time{},
		ownerUID:       uint32(uid),
		loopback:       loopbackAddresses,
		localAddresses: localAddresses,
		audit:          nil,
		dns:            newEffectiveDNS(),
		upstreamRoots:  upstreamRoots,
		reloadMu:       sync.Mutex{},
		reloadLoaded:   atomic.Pointer[func()]{},
		hostInitMu:     sync.Mutex{},
		mu:             sync.Mutex{},
		hosts:          make(map[string]*host),
		networks:       make(map[*networkRuntime]struct{}),
		shells:         make(map[string]*shellSession),
		serving:        false,
		stopping:       false,
		stop:           make(chan struct{}),
	}, nil
}

// SocketPath returns the daemon's private JSON-RPC socket.
func (daemon *Daemon) SocketPath() string {
	return filepath.Join(daemon.dirs.Runtime, daemonSocketName)
}

// Serve acquires the single-instance lock and serves until ctx or Daemon.Stop stops it.
func (daemon *Daemon) Serve(ctx context.Context) error {
	daemon.mu.Lock()
	if daemon.serving {
		daemon.mu.Unlock()
		return errors.New("daemon is already serving")
	}

	daemon.serving = true
	daemon.started = time.Now()
	daemon.mu.Unlock()

	if err := daemon.ensureDirectories(); err != nil {
		return err
	}

	lock, err := acquireDaemonLock(filepath.Join(daemon.dirs.Runtime, daemonLockName))
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Close(); err != nil {
			daemon.logger.WarnContext(ctx, "daemon lock cleanup failed", logging.Err(err))
		}
	}()

	auditLog, err := audit.Open(filepath.Join(daemon.dirs.State, "audit"), audit.Options{
		MaxBytes: 0,
		MaxFiles: 0,
		Clock:    nil,
		Logger:   daemon.logger,
	})
	if err != nil {
		return fmt.Errorf("open egress audit log: %w", err)
	}

	daemon.audit = auditLog
	defer func() {
		if err := auditLog.Close(); err != nil {
			daemon.logger.WarnContext(ctx, "egress audit log cleanup failed", logging.Err(err))
		}
	}()

	listener, err := daemon.listen()
	if err != nil {
		return err
	}
	defer func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			daemon.logger.WarnContext(ctx, "daemon listener cleanup failed", logging.Err(err))
		}
	}()

	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := daemon.reconcile(serveCtx); err != nil {
		daemon.logger.ErrorContext(serveCtx, "initial host VM reconciliation failed", logging.Err(err))
	}

	var workers sync.WaitGroup
	workers.Go(func() {
		daemon.dns.runContinuity(serveCtx, daemon, applyPowerEvent)
	})
	workers.Go(func() {
		daemon.reloadLoop(serveCtx)
	})

	stopAccept := context.AfterFunc(serveCtx, func() {
		_ = listener.Close()
	})
	defer stopAccept()

	workers.Go(func() {
		select {
		case <-daemon.stop:
			cancel()
		case <-serveCtx.Done():
		}
	})

	acceptErr := daemon.accept(serveCtx, listener)

	intentional := serveCtx.Err() != nil
	if intentional {
		stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), daemon.stopTimeout)
		stopErr := daemon.stopAll(stopCtx)

		stopCancel()

		if stopErr != nil {
			acceptErr = errors.Join(acceptErr, stopErr)
		}
	} else {
		daemon.detachAll()
	}

	cancel()
	workers.Wait()

	if intentional && (acceptErr == nil || errors.Is(acceptErr, net.ErrClosed)) {
		return nil
	}

	return acceptErr
}

func (daemon *Daemon) ensureDirectories() error {
	for _, dir := range []string{
		daemon.dirs.Config,
		filepath.Join(daemon.dirs.Config, "hosts"),
		filepath.Join(daemon.dirs.Config, "presets"),
		daemon.dirs.State,
	} {
		if err := ensureDirectory(dir); err != nil {
			return err
		}
	}

	if err := paths.EnsureRuntime(daemon.dirs.Runtime); err != nil {
		return fmt.Errorf("ensure private runtime directory: %w", err)
	}

	return nil
}

func ensureDirectory(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create private directory %s: %w", dir, err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect private directory %s: %w", dir, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("private path %s must be a directory, not a symlink", dir)
	}

	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("private directory %s has mode %04o; run chmod 700 %q", dir, info.Mode().Perm(), dir)
	}

	return nil
}

func (daemon *Daemon) listen() (*net.UnixListener, error) {
	socketPath := daemon.SocketPath()
	if err := paths.CheckSocketPath(socketPath); err != nil {
		return nil, fmt.Errorf("validate daemon socket path: %w", err)
	}

	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale daemon socket: %w", err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen on daemon socket %s: %w", socketPath, err)
	}

	listener.SetUnlinkOnClose(true)

	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("set daemon socket mode: %w", err)
	}

	return listener, nil
}

func (daemon *Daemon) accept(ctx context.Context, listener *net.UnixListener) error {
	var handlers sync.WaitGroup
	defer handlers.Wait()

	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("accept daemon connection: %w", err)
		}

		handlers.Go(func() {
			daemon.handleConnection(ctx, conn)
		})
	}
}

func (daemon *Daemon) status() api.DaemonStatusResult {
	daemon.mu.Lock()
	started := daemon.started

	hosts := make([]*host, 0, len(daemon.hosts))
	for _, actor := range daemon.hosts {
		hosts = append(hosts, actor)
	}
	daemon.mu.Unlock()

	result := api.DaemonStatusResult{
		Version:       daemon.version,
		PID:           os.Getpid(),
		UptimeSeconds: uint64(time.Since(started).Seconds()),
		Hosts:         make([]api.Host, 0, len(hosts)),
	}

	for _, actor := range hosts {
		result.Hosts = append(result.Hosts, actor.status())
	}

	slices.SortFunc(result.Hosts, func(left, right api.Host) int {
		return stringsCompare(left.Name, right.Name)
	})

	return result
}

func stringsCompare(left, right string) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

func (daemon *Daemon) requestStop() {
	daemon.mu.Lock()
	defer daemon.mu.Unlock()

	if daemon.stopping {
		return
	}

	daemon.stopping = true
	close(daemon.stop)
}

func (daemon *Daemon) host(name string) (*host, bool) {
	daemon.mu.Lock()
	defer daemon.mu.Unlock()

	actor, ok := daemon.hosts[name]

	return actor, ok
}

func (daemon *Daemon) ensureHost(ctx context.Context, name string) (*host, error) {
	daemon.hostInitMu.Lock()
	defer daemon.hostInitMu.Unlock()

	return daemon.ensureHostLocked(ctx, name)
}

// ensureHostLocked requires hostInitMu so recovery cannot race fresh CA provisioning.
func (daemon *Daemon) ensureHostLocked(ctx context.Context, name string) (*host, error) {
	daemon.mu.Lock()
	if actor, ok := daemon.hosts[name]; ok {
		daemon.mu.Unlock()
		return actor, nil
	}

	actor, err := newHost(ctx, daemon, name)
	if err != nil {
		daemon.mu.Unlock()
		return nil, err
	}

	daemon.hosts[name] = actor
	daemon.mu.Unlock()

	return actor, nil
}

func (daemon *Daemon) removeHost(name string) {
	daemon.mu.Lock()
	delete(daemon.hosts, name)
	daemon.mu.Unlock()
}

func (daemon *Daemon) stopAll(ctx context.Context) error {
	daemon.mu.Lock()

	hosts := make([]*host, 0, len(daemon.hosts))
	for _, actor := range daemon.hosts {
		hosts = append(hosts, actor)
	}
	daemon.mu.Unlock()

	var errs []error

	for _, actor := range hosts {
		if err := actor.stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("stop host VM %q: %w", actor.name, err))
		}

		if err := actor.close(); err != nil {
			errs = append(errs, fmt.Errorf("close host VM %q services: %w", actor.name, err))
		}
	}

	return errors.Join(errs...)
}

func (daemon *Daemon) detachAll() {
	daemon.mu.Lock()

	hosts := make([]*host, 0, len(daemon.hosts))
	for _, actor := range daemon.hosts {
		hosts = append(hosts, actor)
	}
	daemon.mu.Unlock()

	for _, actor := range hosts {
		actor.detach()
	}
}

func (daemon *Daemon) isPublishedPort(port uint16) bool {
	daemon.mu.Lock()

	networks := make([]*networkRuntime, 0, len(daemon.networks))
	for runtime := range daemon.networks {
		networks = append(networks, runtime)
	}
	daemon.mu.Unlock()

	for _, runtime := range networks {
		for _, published := range runtime.publisher.Ports() {
			if published.HostPort == port {
				return true
			}
		}
	}

	return false
}

func (daemon *Daemon) registerNetwork(runtime *networkRuntime) {
	daemon.mu.Lock()
	daemon.networks[runtime] = struct{}{}
	daemon.mu.Unlock()
}

func (daemon *Daemon) unregisterNetwork(runtime *networkRuntime) {
	daemon.mu.Lock()
	delete(daemon.networks, runtime)
	daemon.mu.Unlock()
}

func closeAll(closers ...io.Closer) error {
	var errs []error

	for _, closer := range closers {
		if closer == nil {
			continue
		}

		if err := closer.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}
