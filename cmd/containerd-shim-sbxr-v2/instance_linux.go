package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moby/sys/mountinfo"

	"github.com/containerd/nerdbox/pkg/vm"
	"github.com/containerd/ttrpc"
	"github.com/hashicorp/yamux"
	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/protocol/workload"
)

type remoteManager struct {
	network chan net.Conn
}

type share struct {
	path     string
	readOnly bool
}

type instance struct {
	mounts   []*mountinfo.Info
	projects []workload.ProjectMount
	network  chan net.Conn
	cpus     uint8
	memory   uint32
	shares   map[string]share
	session  *yamux.Session
	client   *ttrpc.Client
	cancel   context.CancelFunc
}

func (m *remoteManager) NewInstance(context.Context, string) (vm.Instance, error) {
	mounts, err := mountinfo.GetMounts(nil)
	if err != nil {
		return nil, fmt.Errorf("read Docker mount table: %w", err)
	}

	return &instance{mounts: mounts, network: m.network, shares: make(map[string]share), projects: nil, cpus: 0, memory: 0, session: nil, client: nil, cancel: nil}, nil
}

func (v *instance) AddFS(_ context.Context, tag, path string, opts ...vm.MountOpt) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("unsupported workload share path %q", path)
	}

	var conf vm.MountConfig
	for _, opt := range opts {
		opt(&conf)
	}

	if project, ok := projectMount(v.mounts, tag, path, conf.Readonly); ok {
		v.projects = append(v.projects, project)
		return nil
	}

	export := share{path: path, readOnly: conf.Readonly}
	v.shares[tag] = export

	return nil
}

func (*instance) AddDisk(context.Context, string, string, ...vm.MountOpt) error {
	return errors.New("guest-local block devices cannot be attached to a physical-host workload VM")
}

func (*instance) AddNIC(context.Context, string, net.HardwareAddr, vm.NetworkMode, ...vm.NetworkOpt) error {
	return errors.New("an engine-local network socket cannot be attached to a physical-host workload VM")
}

func (v *instance) SetCPUAndMemory(_ context.Context, cpus uint8, memory uint32) error {
	v.cpus, v.memory = cpus, memory
	return nil
}

func (v *instance) Start(ctx context.Context, _ ...vm.StartOpt) error {
	conn, err := vsock.DialContext(ctx, vsock.Host, workload.EnginePort, nil)
	if err != nil {
		return fmt.Errorf("connect to physical-host workload broker: %w", err)
	}

	if err := workload.WriteResources(conn, v.cpus, v.memory); err != nil {
		_ = conn.Close()
		return fmt.Errorf("request workload launch: %w", err)
	}

	data, err := json.Marshal(v.projects)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("encode workload project devices: %w", err)
	}

	if err := workload.WriteString(conn, string(data)); err != nil {
		_ = conn.Close()
		return fmt.Errorf("request project devices: %w", err)
	}

	v.session, err = yamux.Client(conn, nil)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("open physical-host workload session: %w", err)
	}

	lifetime, cancel := context.WithCancel(context.Background())
	v.cancel = cancel

	ready := make(chan net.Conn, 1)
	go v.callbacks(lifetime, ready)

	timer := time.NewTimer(time.Minute)
	defer timer.Stop()

	select {
	case rpc := <-ready:
		v.client = ttrpc.NewClient(rpc)
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for workload task agent: %w", ctx.Err())
	case <-v.session.CloseChan():
		return errors.New("physical host closed the workload session during boot")
	case <-timer.C:
		return errors.New("timed out waiting for workload task agent")
	}
}

func (v *instance) callbacks(ctx context.Context, ready chan<- net.Conn) {
	for {
		conn, err := v.session.Accept()
		if err != nil {
			return
		}

		go func() {
			var kind [1]byte
			if _, err := io.ReadFull(conn, kind[:]); err != nil {
				_ = conn.Close()
				return
			}

			switch kind[0] {
			case workload.Control:
				select {
				case ready <- conn:
				case <-ctx.Done():
					_ = conn.Close()
				}
			case workload.NetworkChannel:
				select {
				case v.network <- conn:
				case <-ctx.Done():
					_ = conn.Close()
				}
			case workload.Filesystem:
				defer func() { _ = conn.Close() }()

				if err := v.serveFilesystem(ctx, conn); err != nil && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, err)
				}
			default:
				_ = conn.Close()
			}
		}()
	}
}

func (v *instance) serveFilesystem(ctx context.Context, stream net.Conn) error {
	tag, err := workload.ReadString(stream)
	if err != nil {
		return fmt.Errorf("read filesystem tag: %w", err)
	}

	for _, p := range v.projects {
		if p.Tag == tag {
			if err := workload.WriteString(stream, "virtiofs"); err != nil {
				return fmt.Errorf("select project device: %w", err)
			}

			return nil
		}
	}

	export, ok := v.shares[tag]
	if !ok {
		return fmt.Errorf("unknown workload filesystem %q", tag)
	}

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("create filesystem pipe: %w", err)
	}

	child := os.NewFile(uintptr(fds[0]), "filesystem-server")
	defer func() { _ = child.Close() }()

	local := os.NewFile(uintptr(fds[1]), "filesystem-relay")

	defer func() { _ = local.Close() }()

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate filesystem helper: %w", err)
	}

	mode := "rw"
	if export.readOnly {
		mode = "ro"
	}

	cmd := exec.CommandContext(ctx, self, "serve-export", mode, export.path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNS, Pdeathsig: unix.SIGKILL}
	cmd.ExtraFiles = []*os.File{child}

	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start filesystem server: %w", err)
	}

	_ = child.Close()

	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	if err := workload.WriteString(stream, "fuse"); err != nil {
		return fmt.Errorf("select remote filesystem: %w", err)
	}

	if err := workload.RelayFilesystem(stream, local); err != nil {
		return fmt.Errorf("relay filesystem: %w", err)
	}

	return nil
}

func (v *instance) Client() *ttrpc.Client { return v.client }

type stdioStream struct{ *yamux.Stream }

// CloseWrite sends yamux's ordered FIN after the last stdin byte.
func (s stdioStream) CloseWrite() error {
	if err := s.Close(); err != nil {
		return fmt.Errorf("finish workload stdin: %w", err)
	}

	return nil
}

func (v *instance) StartStream(_ context.Context, id string, _ ...vm.StreamOpt) (net.Conn, error) {
	conn, err := v.session.OpenStream()
	if err != nil {
		return nil, fmt.Errorf("open workload stdio: %w", err)
	}

	if err := workload.WriteString(conn, id); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("send stream identifier: %w", err)
	}

	ack, err := workload.ReadString(conn)
	if err != nil || ack != id {
		_ = conn.Close()
		return nil, fmt.Errorf("workload stream %q was not acknowledged", id)
	}

	return stdioStream{Stream: conn}, nil
}

func (v *instance) Shutdown(context.Context) error {
	if v.cancel != nil {
		v.cancel()
	}

	if v.client != nil {
		_ = v.client.Close()
	}

	if v.session != nil {
		_ = v.session.Close()
	}

	return nil
}
