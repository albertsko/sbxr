package vmrun

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

// Host supervises a VM and reports its launch result through inherited fd 3.
func Host(ctx context.Context, store vmstore.Store, name string) error {
	syscall.Umask(0o077) // This dedicated process and its child bind private sockets from creation.

	ready := os.NewFile(3, "startup result")
	defer func() { _ = ready.Close() }()

	return host(ctx, store, name, ready)
}

func host(ctx context.Context, store vmstore.Store, name string, ready io.Writer) (result error) {
	reported := false
	defer func() {
		if !reported {
			message := "VM exited before startup"
			if result != nil {
				message = result.Error()
			}

			_ = guestapi.WriteFrame(ready, startup{Error: message, Status: proto.Status{}})
		}
	}()

	lock, err := store.Lock(name)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}

	defer func() { _ = lock.Close() }()

	config, err := store.Read(name)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}

	diskPath := filepath.Join(store.State, "vms", name, "disk.raw")

	disk, err := os.Stat(diskPath)
	if err != nil {
		return fmt.Errorf("inspect VM disk: %w", err)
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

	netRuntime, err := network.New(ctx)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}
	defer netRuntime.Close()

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

	child, release, err := launchChild(context.Background(), executable, lock, boot, netRuntime.Guest)
	if err != nil {
		return fmt.Errorf("VM host: %w", err)
	}
	defer release()

	_ = netRuntime.Guest.Close()

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	guest := guestclient.New(filepath.Join(run, "agent.sock"))
	state := &hostControl{
		guest:  guest,
		stop:   make(chan bool, 1),
		done:   make(chan struct{}),
		status: proto.Status{State: "starting", Workload: "pending", Reason: "", ExitCode: nil, Signal: ""},
		mu:     sync.Mutex{},
	}
	//nolint:exhaustruct_v5 // Other HTTP settings use defaults for the private socket.
	server := &http.Server{Handler: state, ReadHeaderTimeout: 5 * time.Second}

	serving := make(chan error, 1)
	go func() { serving <- server.Serve(peerListener{listener}) }()

	bootCtx, cancelBoot := context.WithTimeout(ctx, 60*time.Second)
	defer cancelBoot()

	initialized := make(chan startup, 1)

	go func() {
		status, err := initializeGuest(bootCtx, guest, name, config, filepath.Join(run, "agent.sock"))

		reply := startup{Status: status, Error: ""}
		if err != nil {
			reply.Error = err.Error()
		}

		initialized <- reply
	}()

	reported, result = superviseHost(ctx, state, child.Process, exited, serving, initialized, ready)

	cancelBoot()
	netRuntime.Close()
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

	data, err := json.Marshal(config)
	if err != nil {
		return proto.Status{}, fmt.Errorf("encode boot config: %w", err)
	}

	status, err := guest.Workload(ctx, proto.WorkloadInitialize, proto.Initialize{Name: name, Config: data})
	if err != nil {
		return proto.Status{}, fmt.Errorf("initialize guest: %w", err)
	}

	return status, nil
}

type hostControl struct {
	mu     sync.Mutex
	guest  *guestclient.Client
	status proto.Status
	stop   chan bool
	done   chan struct{}
}

func (h *hostControl) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("X-Sbxr-Version", Version)

	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/v1/status":
		h.mu.Lock()
		status := h.status
		h.mu.Unlock()

		if status.State == "running" {
			current, err := h.guest.Workload(request.Context(), proto.WorkloadStatus, struct{}{})
			if err != nil {
				http.Error(writer, err.Error(), http.StatusServiceUnavailable)
				return
			}

			status = current
		}

		writer.Header().Set("Content-Type", "application/json")
		_ = json.MarshalWrite(writer, status)
	case request.Method == http.MethodPost && request.URL.Path == "/v1/stop":
		select {
		case h.stop <- request.URL.Query().Get("force") == "1":
		case <-h.done:
		case <-request.Context().Done():
			return
		}

		timer := time.NewTimer(31 * time.Second)
		defer timer.Stop()

		select {
		case <-h.done:
			writer.WriteHeader(http.StatusOK)
		case <-timer.C:
			http.Error(writer, "VM stop timed out; use --force", http.StatusGatewayTimeout)
		case <-request.Context().Done():
		}
	default:
		http.NotFound(writer, request)
	}
}

func superviseHost(
	ctx context.Context, state *hostControl, child *os.Process, exited <-chan error,
	serving <-chan error, initialized <-chan startup, ready io.Writer,
) (bool, error) {
	reported, stopping := false, false

	var result error

	for {
		select {
		case reply := <-initialized:
			initialized = nil

			if reply.Error != "" {
				_ = child.Kill()
				result = errors.New(reply.Error)

				continue
			}

			state.mu.Lock()
			state.status = reply.Status
			state.mu.Unlock()

			reported = true

			if err := guestapi.WriteFrame(ready, reply); err != nil {
				_ = child.Kill()
				result = fmt.Errorf("report startup: %w", err)
			}

			if file, ok := ready.(*os.File); ok {
				_ = file.Close()
			}
		case force := <-state.stop:
			if force {
				_ = child.Kill()
				stopping = true

				continue
			}

			if stopping {
				continue
			}

			stopping = true

			state.mu.Lock()
			state.status.State = "stopping"

			state.mu.Unlock()
			go func() { _, _ = state.guest.Workload(ctx, proto.WorkloadStop, struct{}{}) }()
		case err := <-exited:
			if err != nil && !stopping {
				result = errors.Join(result, fmt.Errorf("VM child exited: %w", err))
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
	}
}

func prepareSockets(run string) error {
	for _, socket := range []string{"ctl.sock", "agent.sock"} {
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
