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
	if err := paths.ValidateVMName(name); err != nil {
		return proto.Status{}, fmt.Errorf("VM status: %w", err)
	}

	var status proto.Status

	err := controlRequest(ctx, store, name, http.MethodGet, "/v1/status", &status)
	if err == nil {
		return status, nil
	}

	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return proto.Status{}, fmt.Errorf("VM status: %w", err)
	}

	lock, lockErr := store.Lock(name)
	if lockErr != nil {
		return proto.Status{}, fmt.Errorf("starting or stopping: %w", lockErr)
	}

	defer func() { _ = lock.Close() }()

	if _, err := store.Read(name); err != nil {
		return proto.Status{}, fmt.Errorf("VM status: %w", err)
	}

	return proto.Status{State: "stopped", Workload: "none", Reason: "", ExitCode: nil, Signal: "", DockerError: ""}, nil
}

// Stop waits until the VM child has exited and its disk lock has been released.
func Stop(ctx context.Context, store vmstore.Store, name string, force bool) error {
	if err := paths.ValidateVMName(name); err != nil {
		return fmt.Errorf("VM control: %w", err)
	}

	path := "/v1/stop"
	if force {
		path += "?force=1"
	}

	err := controlRequest(ctx, store, name, http.MethodPost, path, nil)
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

func controlRequest(ctx context.Context, store vmstore.Store, name, method, path string, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()

	//nolint:exhaustruct_v5 // Unix-only transport uses default HTTP settings.
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", controlPath(store, name))
		if err != nil {
			return nil, fmt.Errorf("dial VM control: %w", err)
		}

		unixConn, ok := conn.(*net.UnixConn)
		if !ok {
			_ = conn.Close()
			return nil, errors.New("control connection is not a Unix socket")
		}

		peer, err := unixpeer.Credentials(unixConn)
		if err != nil || int64(peer.UID) != int64(os.Getuid()) {
			_ = conn.Close()
			return nil, errors.New("VM control peer UID rejected")
		}

		return conn, nil
	}}
	defer transport.CloseIdleConnections()

	request, err := http.NewRequestWithContext(ctx, method, "http://vm"+path, nil)
	if err != nil {
		return fmt.Errorf("create control request: %w", err)
	}

	//nolint:exhaustruct_v5 // The request context supplies the deadline.
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return fmt.Errorf("VM control request: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("VM control: %s: %s", response.Status, data)
	}

	if result != nil {
		if err := json.UnmarshalRead(io.LimitReader(response.Body, 1<<20), result); err != nil {
			return fmt.Errorf("decode VM status: %w", err)
		}
	}

	return nil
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
