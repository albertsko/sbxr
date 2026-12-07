package vmrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmstore"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

type startup struct {
	Status proto.Status `json:"status"`
	Error  string       `json:"error,omitzero"`
}

func startupResult(reader io.Reader) (proto.Status, error) {
	var result startup
	if err := guestapi.ReadFrame(reader, &result); err != nil {
		return proto.Status{}, fmt.Errorf("read VM startup: %w", err)
	}

	if result.Error != "" {
		return result.Status, errors.New(result.Error)
	}

	if result.Status.Workload == "failed" {
		return result.Status, fmt.Errorf("workload failed: %s", result.Status.Reason)
	}

	return result.Status, nil
}

// Start waits for guest readiness and its workload launch disposition.
func Start(ctx context.Context, store vmstore.Store, name string, ports *[]vm.Port) (proto.Status, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return proto.Status{}, fmt.Errorf("start VM: %w", err)
	}

	args, err := hostArguments(name, ports)
	if err != nil {
		return proto.Status{}, err
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		return proto.Status{}, fmt.Errorf("create startup pipe: %w", err)
	}

	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()

	executable, err := os.Executable()
	if err != nil {
		return proto.Status{}, fmt.Errorf("locate executable: %w", err)
	}

	child := exec.CommandContext(context.Background(), executable, args...)

	child.Env = append(
		os.Environ(),
		"SBXR_PRIVATE_STATE="+store.State,
		"SBXR_PRIVATE_RUN="+store.Run,
		"SBXR_PRIVATE_CACHE="+store.Cache,
	)
	child.ExtraFiles = []*os.File{writer}
	child.Stderr = os.Stderr

	//nolint:exhaustruct_v5 // A detached session uses other process defaults.
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return proto.Status{}, fmt.Errorf("start VM host: %w", err)
	}

	_ = writer.Close()
	waited := make(chan struct{})

	go func() { _ = child.Wait(); close(waited) }()

	stop := context.AfterFunc(ctx, func() { _ = child.Process.Kill(); _ = reader.Close() })

	status, err := awaitStartup(reader, stop)
	if err != nil && status.State != vmRunning && status.State != vmStopping {
		_ = child.Process.Kill()

		<-waited
	}

	return status, err
}

func awaitStartup(reader io.Reader, stop func() bool) (proto.Status, error) {
	status, err := startupResult(reader)

	stop()

	return status, err
}

func hostArguments(name string, ports *[]vm.Port) ([]string, error) {
	args := []string{"__vm-host", name}
	if ports == nil {
		return args, nil
	}

	if len(*ports) == 0 {
		return append(args, "--clear-ports"), nil
	}

	for _, port := range *ports {
		normalized, err := port.Normalized()
		if err != nil {
			return nil, fmt.Errorf("start VM ports: %w", err)
		}

		args = append(args, "-p", normalized.String())
	}

	return args, nil
}
