package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	task "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/ttrpc"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"
)

// Docker places its network endpoint in the engine kernel's /proc/<task-pid>/ns/net.
type dockerManager struct {
	remoteManager
	life   context.Context
	anchor *exec.Cmd
}

func newDockerManager(ctx context.Context) (*dockerManager, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/sleep", "infinity")

	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNET, Pdeathsig: unix.SIGKILL}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("create Docker endpoint namespace: %w", err)
	}
	go func() { _ = cmd.Wait() }()

	return &dockerManager{network: make(chan net.Conn, 1), life: ctx, anchor: cmd}, nil
}

func (m *dockerManager) UnaryServerInterceptor() ttrpc.UnaryServerInterceptor {
	return func(ctx context.Context, decode ttrpc.Unmarshaler, _ *ttrpc.UnaryServerInfo, next ttrpc.Method) (any, error) {
		response, err := next(ctx, func(msg any) error {
			if err := decode(msg); err != nil {
				return err
			}

			if start, ok := msg.(*task.StartRequest); ok && start.ExecID == "" {
				return m.connectNetwork(ctx)
			}

			if create, ok := msg.(*task.CreateTaskRequest); ok {
				return prepareBundle(create.Bundle)
			}

			return nil
		})
		if err != nil {
			return nil, err
		}

		pid := uint32(m.anchor.Process.Pid) //nolint:gosec // Linux PIDs are positive signed 32-bit values.

		switch r := response.(type) {
		case *task.CreateTaskResponse:
			r.Pid = pid
		case *task.StateResponse:
			r.Pid = pid
		case *task.StartResponse:
			r.Pid = pid
		case *task.ConnectResponse:
			r.TaskPid = pid
		}

		return response, nil
	}
}

// Give each regular-file bind its own export directory. The peer can only reach the selected file.
func prepareBundle(dir string) error {
	path := filepath.Join(dir, "config.json")

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read Docker bundle: %w", err)
	}

	var spec specs.Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("decode Docker bundle: %w", err)
	}

	for i := range spec.Mounts {
		if err := prepareBind(dir, i, &spec.Mounts[i]); err != nil {
			return err
		}
	}

	if spec.Linux != nil {
		for _, kind := range []specs.LinuxNamespaceType{specs.NetworkNamespace, specs.PIDNamespace} {
			if !slices.ContainsFunc(spec.Linux.Namespaces, func(ns specs.LinuxNamespace) bool { return ns.Type == kind }) {
				return fmt.Errorf("sharing the engine %s namespace requires --runtime=runc", kind)
			}
		}

		spec.Linux.CgroupsPath = "/sbxr"
		for i := range spec.Linux.Namespaces {
			ns := &spec.Linux.Namespaces[i]
			if ns.Path != "" {
				return fmt.Errorf("workload cannot join engine %s namespace at %s", ns.Type, ns.Path)
			}

			if ns.Type == specs.NetworkNamespace {
				ns.Path = "/proc/1/ns/net"
			}
		}
	}

	data, err = json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("encode workload OCI bundle: %w", err)
	}

	if err := os.WriteFile(path+".next", data, 0o600); err != nil {
		return fmt.Errorf("write workload OCI bundle: %w", err)
	}

	if err := os.Rename(path+".next", path); err != nil {
		return fmt.Errorf("install workload OCI bundle: %w", err)
	}

	return nil
}

// A single-file share gets an export directory containing only that file.
func prepareBind(dir string, index int, m *specs.Mount) error {
	if m.Type != "bind" {
		return nil
	}

	info, err := os.Stat(m.Source)
	if err != nil {
		return fmt.Errorf("inspect Docker bind: %w", err)
	}

	switch {
	case info.IsDir():
		return nil
	case info.Mode()&os.ModeSocket != 0:
		m.Type, m.Options = "uds", nil
		return nil
	case !info.Mode().IsRegular():
		return fmt.Errorf("unsupported Docker bind type %s for %s", info.Mode(), m.Destination)
	}

	dest := filepath.Join(dir, "sbxr-files", strconv.Itoa(index), filepath.Base(m.Source))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return fmt.Errorf("prepare file export: %w", err)
	}

	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create file export: %w", err)
	}

	_ = file.Close()

	if err := unix.Mount(m.Source, dest, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind Docker file: %w", err)
	}

	m.Source = dest

	return nil
}
