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
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
)

// Version is the executable's version reported on control replies.
var Version = "dev"

func controlPath(store vmstore.Store, name string) string {
	return filepath.Join(store.Run, "vms", name, "ctl.sock")
}

// Status returns live guest state, or stopped only after verifying disk ownership.
func Status(ctx context.Context, store vmstore.Store, name string) (proto.Status, error) {
	status, _, err := StatusVersion(ctx, store, name)
	return status, err
}

// ControlStatus is the host status reply. Hosts older than DNS diagnostics omit DNS.
type ControlStatus struct {
	proto.Status
	DNS *network.DNSState `json:"dns,omitzero"`
}

// Inspect returns status with live DNS diagnostics and the responding host's executable version.
// A stopped VM is reported only after verifying disk ownership.
func Inspect(ctx context.Context, store vmstore.Store, name string) (ControlStatus, string, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return ControlStatus{}, "", fmt.Errorf("VM status: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	var status ControlStatus

	version, err := controlRequestVersion(ctx, store, name, http.MethodGet, "/v1/status", &status)
	if err == nil {
		switch status.State {
		case vmRunning, vmStarting, vmStopping:
			return status, version, nil
		default:
			return ControlStatus{}, version, fmt.Errorf("VM status: invalid host state %q", status.State)
		}
	}

	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return ControlStatus{}, version, fmt.Errorf("VM status: %w", err)
	}

	lock, lockErr := store.Lock(name)
	if lockErr != nil {
		return ControlStatus{}, version, fmt.Errorf("starting or stopping: %w", lockErr)
	}

	defer func() { _ = lock.Close() }()

	if _, err := store.Read(name); err != nil {
		return ControlStatus{}, version, fmt.Errorf("VM status: %w", err)
	}

	stopped := proto.Status{State: "stopped", Workload: "none", Reason: "", ExitCode: nil, Signal: "", DockerError: ""}

	return ControlStatus{Status: stopped, DNS: nil}, "", nil
}

// StatusVersion returns status and the responding host's executable version.
func StatusVersion(ctx context.Context, store vmstore.Store, name string) (proto.Status, string, error) {
	status, version, err := Inspect(ctx, store, name)

	return status.Status, version, err
}

// Stop waits until the VM child has exited and its disk lock has been released.
func Stop(ctx context.Context, store vmstore.Store, name string, force bool) error {
	if err := paths.ValidateVMName(name); err != nil {
		return fmt.Errorf("VM control: %w", err)
	}

	err := StopHost(ctx, store, name, force)
	if err == nil {
		return nil
	}

	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("VM control: %w", err)
	}

	status, err := Status(ctx, store, name)
	if err != nil {
		return fmt.Errorf("VM control: %w", err)
	}

	if status.State != "stopped" {
		return vmstore.ErrBusy
	}

	return nil
}

// StopHost sends a validated stop request without consulting the VM definition.
func StopHost(ctx context.Context, store vmstore.Store, name string, force bool) error {
	if err := paths.ValidateVMName(name); err != nil {
		return fmt.Errorf("VM control: %w", err)
	}

	path := "/v1/stop"
	if force {
		path += "?force=1"
	}

	return controlRequest(ctx, store, name, http.MethodPost, path, nil)
}

func controlRequest(ctx context.Context, store vmstore.Store, name, method, path string, result any) error {
	_, err := controlRequestVersion(ctx, store, name, method, path, result)
	return err
}

func controlRequestVersion(
	ctx context.Context,
	store vmstore.Store,
	name, method, path string,
	result any,
) (string, error) {
	socket := controlPath(store, name)
	if err := paths.CheckSocketPath(socket); err != nil {
		return "", fmt.Errorf("VM control: %w", err)
	}

	info, err := os.Lstat(filepath.Dir(socket))
	if err == nil && !info.IsDir() {
		return "", errors.New("VM runtime path is not a real directory")
	}

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect VM runtime: %w", err)
	}

	// Inspection and dial assume the state directory is private (0700), so same-user races are not a boundary.
	info, err = os.Lstat(socket)
	if err == nil && info.Mode()&os.ModeSocket == 0 {
		return "", errors.New("VM control path is not a socket")
	}

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect VM control socket: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()

	//nolint:exhaustruct_v5 // Unix-only transport uses default HTTP settings.
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := unixpeer.DialContext(ctx, socket)
		if err != nil {
			return nil, fmt.Errorf("dial VM control: %w", err)
		}

		return conn, nil
	}}
	defer transport.CloseIdleConnections()

	request, err := http.NewRequestWithContext(ctx, method, "http://vm"+path, nil)
	if err != nil {
		return "", fmt.Errorf("create control request: %w", err)
	}

	//nolint:exhaustruct_v5 // The request context supplies the deadline.
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("VM control request: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	version := response.Header.Get("X-Sbxr-Version")
	if version == "" {
		return "", errors.New("VM control response missing version header X-Sbxr-Version")
	}

	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return version, fmt.Errorf("VM control: %s: %s", response.Status, data)
	}

	if result != nil {
		data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		if err != nil {
			return version, fmt.Errorf("read VM status: %w", err)
		}

		if len(data) > 1<<20 {
			return version, errors.New("VM status exceeds 1 MiB")
		}

		if err := json.Unmarshal(data, result); err != nil {
			return version, fmt.Errorf("decode VM status: %w", err)
		}
	}

	return version, nil
}

type peerListener struct{ net.Listener }

func (listener peerListener) Accept() (net.Conn, error) {
	for {
		conn, err := listener.Listener.Accept()
		if err != nil {
			return nil, fmt.Errorf("accept VM control: %w", err)
		}

		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			_ = conn.Close()
			return nil, errors.New("control connection is not a Unix socket")
		}

		peer, err := unixpeer.Credentials(unixConn)
		if err == nil && int64(peer.UID) == int64(os.Getuid()) {
			return conn, nil
		}

		_ = conn.Close()
	}
}
