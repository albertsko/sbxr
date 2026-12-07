package vmrun

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/host/secrets"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	vmRunning  = "running"
	vmStarting = "starting"
	vmStopping = "stopping"
)

// Host supervises a VM and reports its launch result through inherited fd 3.
func Host(ctx context.Context, store vmstore.Store, name string, ports *[]vm.Port) error {
	signal.Ignore(syscall.SIGPIPE) // Detached hosts survive closed stdout and stderr readers.
	syscall.Umask(0o077)           // This dedicated process and its child bind private sockets from creation.

	ready := os.NewFile(3, "startup result")
	defer func() { _ = ready.Close() }()

	return host(ctx, store, name, ready, ports)
}

func host(ctx context.Context, store vmstore.Store, name string, ready io.Writer, ports *[]vm.Port) (result error) {
	reported := false
	failure := ""

	defer func() {
		if !reported {
			message := "VM exited before startup"
			if result != nil {
				message = result.Error()
			}

			_ = guestapi.WriteFrame(ready, startup{Error: message, Status: proto.Status{}, Failure: failure})
		}
	}()

	lock, err := store.Lock(name)
	if err != nil {
		failure = startupFailure(err)
		return fmt.Errorf("VM host: %w", err)
	}

	defer func() { _ = lock.Close() }()

	config, err := store.Read(name)
	if err != nil {
		failure = startupFailure(err)
		return fmt.Errorf("VM host: %w", err)
	}

	var commit func() error

	if ports != nil {
		config.Ports = append([]vm.Port{}, (*ports)...)
		if err := config.Validate(runtime.GOARCH); err != nil {
			return fmt.Errorf("validate VM override: %w", err)
		}

		commit = func() error { return store.SavePorts(name, config) }
	}

	diskPath := filepath.Join(store.State, "vms", name, "disk.raw")

	diskFile, err := os.OpenFile(diskPath, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open VM disk: %w", err)
	}
	defer func() { _ = diskFile.Close() }()

	disk, err := diskFile.Stat()
	if err != nil {
		return fmt.Errorf("inspect VM disk: %w", err)
	}

	if !disk.Mode().IsRegular() {
		return errors.New("VM disk must be a regular file")
	}

	stat, ok := disk.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return errors.New("VM disk must not have hard links")
	}

	if disk.Size() != config.DiskGiB<<30 {
		return errors.New("disk_gib does not match disk.raw size")
	}

	run := filepath.Join(store.Run, "vms", name)
	if err := paths.EnsureRuntime(run); err != nil {
		return fmt.Errorf("VM host: %w", err)
	}

	if err := prepareSockets(run); err != nil {
		return err
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", controlPath(store, name))
	if err != nil {
		return fmt.Errorf("bind VM control: %w", err)
	}

	defer func() { _ = listener.Close() }()

	if err := os.Chmod(controlPath(store, name), 0o600); err != nil {
		return fmt.Errorf("protect control socket: %w", err)
	}

	netRuntime, closeNetwork, err := startNetwork(ctx, store.State, config)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}
	defer closeNetwork()

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}

	boot := normalBoot(executable, store, name, config)

	console, err := os.OpenFile(boot.ConsolePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("truncate console: %w", err)
	}

	_ = console.Close()

	guest := guestclient.New(filepath.Join(run, "agent.sock"))
	state := &hostControl{
		consolePath: boot.ConsolePath,
		guest:       guest,
		stop:        make(chan stopRequest),
		done:        make(chan struct{}),
		status: proto.Status{
			State:       vmStarting,
			Workload:    "pending",
			Reason:      "",
			ExitCode:    nil,
			Signal:      "",
			DockerError: "",
		},
		mu:          sync.Mutex{},
		dockerError: "",
		dns:         netRuntime.DNSState,
	}

	closeDocker, err := startDocker(ctx, run, boot.ConsolePath, state.recordDocker)
	if err != nil {
		return err
	}
	defer closeDocker()

	child, release, err := launchChild(context.Background(), executable, "normal", lock, boot, netRuntime.Guest)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}
	defer release()

	_ = netRuntime.Guest.Close()

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	//nolint:exhaustruct_v5 // Other HTTP settings use defaults for the private socket.
	server := &http.Server{Handler: state, ReadHeaderTimeout: 5 * time.Second}

	serving := make(chan error, 1)
	go func() { serving <- server.Serve(peerListener{listener}) }()

	bootCtx, cancelBoot := context.WithTimeout(ctx, 60*time.Second)
	defer cancelBoot()

	initialized := make(chan startup, 1)

	go func() {
		status, err := initializeGuest(
			bootCtx,
			guest,
			name,
			config,
			netRuntime.CAPEM(),
			filepath.Join(run, "agent.sock"),
		)

		reply := startup{Status: status, Error: ""}
		if err != nil {
			reply.Error = err.Error()
		}

		initialized <- reply
	}()

	reported, result = superviseHost(ctx, state, child.Process, exited, serving, initialized, ready, commit)

	cancelBoot()
	closeDocker()
	closeNetwork()

	_ = listener.Close()
	_ = os.Remove(filepath.Join(run, "agent.sock"))
	_ = lock.Close()

	close(state.done)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_ = server.Shutdown(shutdownCtx)

	if result != nil {
		return result
	}

	return nil
}

// startNetwork keeps the secret backend alive until all forwarding workers have joined.
func startNetwork(ctx context.Context, state string, config vm.Config) (*network.Runtime, func(), error) {
	credentials := network.CredentialOptions{Rules: config.Credentials, ReadSecret: nil}

	var (
		secretStore *secrets.Store
		err         error
	)
	if len(config.Credentials) != 0 {
		secretStore, err = secrets.Open(ctx, state)
		if err != nil {
			return nil, nil, fmt.Errorf("start VM network: %w", err)
		}

		credentials.ReadSecret = secretStore.Read
	}

	netRuntime, err := network.New(ctx, config.Egress, config.DNS, credentials)
	if err != nil {
		if secretStore != nil {
			_ = secretStore.Close()
		}

		return nil, nil, fmt.Errorf("start VM network: %w", err)
	}

	closeNetwork := sync.OnceFunc(func() {
		netRuntime.Close()

		if secretStore != nil {
			_ = secretStore.Close()
		}
	})
	if err := netRuntime.Publish(ctx, config.Ports); err != nil {
		closeNetwork()
		return nil, nil, fmt.Errorf("start VM network: %w", err)
	}

	return netRuntime, closeNetwork, nil
}

func normalBoot(executable string, store vmstore.Store, name string, config vm.Config) vmm.Config {
	payload := filepath.Join(filepath.Dir(executable), "libexec", "sbxr")

	return vmm.Config{
		LibDir:    payload,
		Kernel:    filepath.Join(payload, "kernel"),
		Initramfs: filepath.Join(payload, "initramfs.cpio"),
		Cmdline:   "sbxr.mode=normal",
		CPUs:      uint8(config.CPUs),       // #nosec G115 -- Store.Read bounds CPUs.
		MemoryMiB: uint32(config.MemoryMiB), // #nosec G115 -- Store.Read bounds memory.
		Disks: []vmm.Disk{
			{ID: vmm.RootBlockID, Path: filepath.Join(store.State, "vms", name, "disk.raw"), ReadOnly: false},
		},
		NetFD: 6,
		MAC:   guestapi.GuestMAC,
		VsockPorts: []vmm.VsockPort{
			{Port: guestapi.AgentPort, Path: filepath.Join(store.Run, "vms", name, "agent.sock"), Listen: true},
		},
		ConsolePath: filepath.Join(store.State, "vms", name, "console.log"),
	}
}

func initializeGuest(
	ctx context.Context,
	guest *guestclient.Client,
	name string,
	config vm.Config,
	caPEM []byte,
	socket string,
) (proto.Status, error) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		if err := guest.Ping(ctx); err == nil {
			break
		}

		select {
		case <-ctx.Done():
			return proto.Status{}, fmt.Errorf("wait for guest readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}

	if err := os.Chmod(socket, 0o600); err != nil {
		return proto.Status{}, fmt.Errorf("protect guest socket: %w", err)
	}

	guestConfig := config
	guestConfig.Credentials = nil

	data, err := json.Marshal(guestConfig)
	if err != nil {
		return proto.Status{}, fmt.Errorf("encode boot config: %w", err)
	}

	status, err := guest.Workload(
		ctx,
		proto.WorkloadInitialize,
		proto.Initialize{Name: name, Config: data, CAPEM: caPEM},
	)
	if err != nil {
		return proto.Status{}, fmt.Errorf("initialize guest: %w", err)
	}

	return status, nil
}

type hostControl struct {
	consolePath string
	dockerError string
	dns         func() network.DNSState
	mu          sync.Mutex
	guest       *guestclient.Client
	status      proto.Status
	stop        chan stopRequest
	done        chan struct{}
}

func (h *hostControl) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("X-Sbxr-Version", Version)

	switch {
	case request.Method == http.MethodPost && (request.URL.Path == "/v1/exec" || request.URL.Path == shellEndpoint):
		h.exec(writer, request)
	case request.Method == http.MethodGet && request.URL.Path == "/v1/status":
		h.mu.Lock()
		status := h.status
		status.DockerError = h.dockerError
		h.mu.Unlock()

		if status.State == vmRunning {
			current, err := h.guest.Workload(request.Context(), proto.WorkloadStatus, struct{}{})
			if err != nil {
				http.Error(writer, err.Error(), http.StatusServiceUnavailable)
				return
			}

			current.DockerError = status.DockerError
			status = current
		}

		reply := ControlStatus{Status: status, DNS: nil}

		if h.dns != nil {
			dns := h.dns()
			reply.DNS = &dns
		}

		writer.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(writer, reply)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/stop":
		failed := make(chan error, 1)
		select {
		case h.stop <- stopRequest{force: request.URL.Query().Get("force") == "1", failed: failed}:
		case <-h.done:
		case <-request.Context().Done():
			return
		}

		timer := time.NewTimer(31 * time.Second)
		defer timer.Stop()

		select {
		case <-h.done:
			writer.WriteHeader(http.StatusOK)
		case err := <-failed:
			http.Error(writer, err.Error(), http.StatusBadGateway)
		case <-timer.C:
			http.Error(writer, "VM stop timed out; use --force", http.StatusGatewayTimeout)
		case <-request.Context().Done():
		}
	default:
		http.NotFound(writer, request)
	}
}

type stopRequest struct {
	force  bool
	failed chan error
}

type hostStop struct {
	stopping, forced, inFlight, acknowledged bool
	waiters                                  []chan error
	result                                   chan error
}

func (stop *hostStop) accept(request stopRequest, state *hostControl, child *os.Process) {
	if !stop.acknowledged {
		stop.waiters = append(stop.waiters, request.failed)
	}

	stop.stopping = true

	state.mu.Lock()
	state.status.State = vmStopping
	state.mu.Unlock()

	if request.force {
		stop.forced = true
		_ = child.Kill()
	}
}

func (stop *hostStop) deliver(ctx context.Context, state *hostControl) {
	if !stop.stopping || stop.forced || stop.inFlight || stop.acknowledged {
		return
	}

	stop.inFlight = true
	go func() { stop.result <- state.guest.StopWorkload(ctx) }()
}

func (stop *hostStop) completed(err error, state *hostControl) {
	stop.inFlight = false
	if stop.forced {
		return
	}

	if err == nil {
		stop.acknowledged = true
		stop.waiters = nil

		return
	}

	stop.stopping = false

	state.mu.Lock()
	state.status.State = vmRunning
	state.mu.Unlock()

	for _, waiter := range stop.waiters {
		if waiter != nil {
			waiter <- err
		}
	}

	stop.waiters = nil
}

func reportStartup(ready io.Writer, reply startup) error {
	if reply.Status.State == vmStopping && reply.Error == "" {
		reply.Error = "VM start interrupted by stop"
	}

	err := guestapi.WriteFrame(ready, reply)
	if file, ok := ready.(*os.File); ok {
		_ = file.Close()
	}

	if errors.Is(err, syscall.EPIPE) {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Warn("startup reader vanished", logging.Err(err))
		return nil
	}

	if err != nil {
		return fmt.Errorf("write startup result: %w", err)
	}

	return nil
}

func superviseHost(
	ctx context.Context, state *hostControl, child *os.Process, exited <-chan error,
	serving <-chan error, initialized <-chan startup, ready io.Writer, commit func() error,
) (bool, error) {
	reported, bootReady := false, false
	stop := hostStop{
		result:       make(chan error, 1),
		stopping:     false,
		forced:       false,
		inFlight:     false,
		acknowledged: false,
		waiters:      nil,
	}

	var (
		result error
		boot   startup
	)

	for {
		select {
		case reply := <-initialized:
			initialized = nil

			if stop.forced {
				continue
			}

			if err := commitReady(ctx, reply, stop.stopping, commit); err != nil {
				_ = child.Kill()
				childErr := <-exited

				return reported, errors.Join(err, childErr)
			}

			bootReady = true
			boot = reply

			state.mu.Lock()

			state.status = reply.Status
			if stop.stopping {
				state.status.State = vmStopping
			}
			state.mu.Unlock()
			stop.deliver(ctx, state)
		case request := <-state.stop:
			stop.accept(request, state, child)

			state.mu.Lock()
			boot.Status = state.status
			state.mu.Unlock()

			if bootReady {
				stop.deliver(ctx, state)
			}
		case err := <-stop.result:
			stop.completed(err, state)
		case err := <-exited:
			if err != nil && !stop.stopping {
				result = errors.Join(result, fmt.Errorf("VM child exited: %w", err))
			}

			if !reported {
				result = errors.Join(result, errors.New("VM stopped before startup completed"))
			}

			return reported, result
		case <-ctx.Done():
			_ = child.Kill()
			childErr := <-exited

			return reported, errors.Join(fmt.Errorf("VM host cancelled: %w", ctx.Err()), childErr)
		case err := <-serving:
			_ = child.Kill()
			childErr := <-exited

			return reported, errors.Join(fmt.Errorf("serve VM control: %w", err), childErr)
		}

		if (bootReady || stop.stopping) && !reported && !stop.forced {
			reported = true

			if err := reportStartup(ready, boot); err != nil {
				_ = child.Kill()
				result = fmt.Errorf("report startup: %w", err)
			}
		}
	}
}

// commitReady publishes the override before any running status is observable.
func commitReady(ctx context.Context, reply startup, stopping bool, commit func() error) error {
	if reply.Error != "" {
		return errors.New(reply.Error)
	}

	if stopping || reply.Status.State != vmRunning || commit == nil {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("VM host cancelled before readiness: %w", err)
	}

	return commit()
}

func prepareSockets(run string) error {
	for _, socket := range []string{"ctl.sock", "agent.sock", "docker.sock"} {
		path := filepath.Join(run, socket)
		if err := paths.CheckSocketPath(path); err != nil {
			return fmt.Errorf("VM host: %w", err)
		}

		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return fmt.Errorf("inspect stale socket: %w", err)
		}

		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("runtime path is not a socket: %s", path)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		conn, dialErr := (&net.Dialer{}).DialContext(ctx, "unix", path)

		cancel()

		if dialErr == nil {
			_ = conn.Close()
			return fmt.Errorf("live socket already exists: %s", path)
		}

		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, os.ErrNotExist) {
			return fmt.Errorf("probe stale socket: %w", dialErr)
		}

		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear stale socket: %w", err)
		}
	}

	return nil
}
