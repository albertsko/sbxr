// Command containerd-shim-sbxr-v2 runs Docker tasks in physical-host microVMs.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"syscall"

	bootstrap "github.com/containerd/containerd/api/runtime/bootstrap/v1"
	"github.com/containerd/containerd/v2/pkg/shim"
	"github.com/containerd/nerdbox/pkg/shim/manager"
	"github.com/containerd/nerdbox/plugins"
	_ "github.com/containerd/nerdbox/plugins/shim/sandbox"
	_ "github.com/containerd/nerdbox/plugins/shim/streaming"
	_ "github.com/containerd/nerdbox/plugins/shim/task"
	_ "github.com/containerd/nerdbox/plugins/shim/transfer"
	"github.com/containerd/plugin"
	"github.com/containerd/plugin/registry"
	"google.golang.org/protobuf/proto"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "serve-network" {
		if err := serveNetwork(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) == 4 && os.Args[1] == "serve-export" {
		if err := serveExport(os.Args[3], os.Args[2] == "ro"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	registry.Register(&plugin.Registration{
		Config: nil, Requires: nil, ConfigMigration: nil, Type: plugins.VMManagerPlugin, ID: "sbxr",
		InitFn: func(ic *plugin.InitContext) (any, error) { return newDockerManager(ic.Context) },
	})

	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	action := os.Args[len(os.Args)-1]
	if slices.Contains(os.Args, "-namespace") && action != "start" && action != "delete" && os.Getenv("SBXR_PRIVATE_MOUNTS") == "" {
		self, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate shim: %w", err)
		}

		args := append([]string{"unshare", "--mount", "--propagation", "private", "--", self}, os.Args[1:]...)
		if err := syscall.Exec("/usr/bin/unshare", args, append(os.Environ(), "SBXR_PRIVATE_MOUNTS=1")); err != nil { //nolint:gosec // Re-execute the installed shim with the original containerd arguments.
			return fmt.Errorf("isolate shim mounts: %w", err)
		}
	}

	manager := manager.New("io.containerd.sbxr.v2")
	if os.Args[len(os.Args)-1] != "start" {
		shim.RunShim(context.Background(), manager)
		return nil
	}

	if err := checkGrouping(); err != nil {
		return err
	}

	// Ubuntu's containerd 2.2 consumes JSON bootstrap results. The SDK emits protobuf.
	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open bootstrap pipe: %w", err)
	}
	defer func() { _ = reader.Close() }()

	out := os.Stdout
	os.Stdout = writer

	shim.RunShim(context.Background(), manager)

	os.Stdout = out
	_ = writer.Close()

	b, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("read shim bootstrap result: %w", err)
	}

	var result bootstrap.BootstrapResult
	if err := proto.Unmarshal(b, &result); err != nil {
		return fmt.Errorf("decode shim address: %w", err)
	}

	if err := json.NewEncoder(out).Encode(map[string]any{"version": result.Version, "protocol": result.Protocol, "address": result.Address}); err != nil {
		return fmt.Errorf("publish shim address: %w", err)
	}

	return nil
}

// The Docker runtime assigns exactly one shim instance to each container.
func checkGrouping() error {
	data, err := os.ReadFile("config.json")
	if err != nil {
		return fmt.Errorf("read Docker runtime annotations: %w", err)
	}

	var spec struct{ Annotations map[string]string }
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("decode Docker runtime annotations: %w", err)
	}

	for _, key := range []string{"io.containerd.runc.v2.group", "io.kubernetes.cri.sandbox-id"} {
		if _, ok := spec.Annotations[key]; ok {
			return fmt.Errorf("annotation %q requests a shared shim, but sbxr assigns each Docker container its own VM", key)
		}
	}

	return nil
}
