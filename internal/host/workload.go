package host

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/albertsko/sbxr/internal/host/vm"
	"github.com/albertsko/sbxr/internal/protocol"
	"github.com/albertsko/sbxr/internal/protocol/workload"
)

// Each engine connection owns exactly one worker. The host chooses every local path.
func serveWorkloads(ctx context.Context, l net.Listener, library string, roots []projectRoot, paths Paths, params protocol.Params) {
	defer closeProjects(roots)

	var workers sync.WaitGroup
	defer workers.Wait()
	defer func() { _ = l.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = l.Close() })
	defer stop()

	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}

		workers.Go(func() {
			defer func() { _ = conn.Close() }()

			if err := runWorkload(ctx, conn, library, roots, paths, params); err != nil && ctx.Err() == nil {
				log.Printf("host %s workload: %v", params.Name, err)
			}
		})
	}
}

func runWorkload(parent context.Context, conn net.Conn, library string, roots []projectRoot, paths Paths, params protocol.Params) error {
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return fmt.Errorf("set workload handshake timeout: %w", err)
	}

	cpus, memory, err := workload.ReadResources(conn)
	if err != nil {
		return fmt.Errorf("read launch resources: %w", err)
	}

	shares, files, err := projectDevices(conn, roots)
	if err != nil {
		return err
	}
	defer closeFiles(files)

	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return fmt.Errorf("clear workload handshake timeout: %w", err)
	}

	if cpus == 0 || cpus > params.CPUs {
		cpus = params.CPUs
	}

	if memory == 0 || memory > params.Memory {
		memory = params.Memory
	}

	session, err := yamux.Server(conn, nil)
	if err != nil {
		return fmt.Errorf("open workload session: %w", err)
	}
	defer func() { _ = session.Close() }()

	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	go func() {
		select {
		case <-session.CloseChan():
			cancel()
		case <-ctx.Done():
		}
	}()

	dir, err := os.MkdirTemp(paths.Run, "vm-")
	if err != nil {
		return fmt.Errorf("create workload directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	osDir := filepath.Join(paths.State, params.Name, "os")
	spec := vm.Config{
		Library: library, Kernel: filepath.Join(osDir, "kernel"), Initrd: filepath.Join(osDir, "workload.initrd"),
		CommandLine: "console=hvc0 panic=1 rdinit=/init", Console: filepath.Join(dir, "console"),
		CPUs: cpus, MemoryMiB: memory, Network: false, Disks: nil, Shares: shares,
		Sockets: []vm.Socket{
			{Port: workload.ControlPort, Path: filepath.Join(dir, "rpc"), GuestListens: false},
			{Port: workload.FilesystemPort, Path: filepath.Join(dir, "fs"), GuestListens: false},
			{Port: workload.NetworkPort, Path: filepath.Join(dir, "network"), GuestListens: false},
			{Port: workload.StreamPort, Path: filepath.Join(dir, "stdio"), GuestListens: true},
		},
	}

	rpc, err := listen(spec.Sockets[0].Path)
	if err != nil {
		return err
	}
	defer func() { _ = rpc.Close() }()

	fs, err := listen(spec.Sockets[1].Path)
	if err != nil {
		return err
	}
	defer func() { _ = fs.Close() }()

	network, err := listen(filepath.Join(dir, "network"))
	if err != nil {
		return err
	}
	defer func() { _ = network.Close() }()

	go forwardGuestChannels(network, session, workload.NetworkChannel)
	go forwardGuestChannels(rpc, session, workload.Control)
	go forwardGuestChannels(fs, session, workload.Filesystem)

	data, err := json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("encode workload devices: %w", err)
	}

	config := filepath.Join(dir, "boot.json")
	if err := os.WriteFile(config, data, 0o600); err != nil {
		return fmt.Errorf("record workload devices: %w", err)
	}

	cmd := exec.CommandContext(ctx, filepath.Join(paths.Bin, "sbxr-vmm"), "-boot-config", config, "-supervised") //nolint:gosec // The host owns the worker and configuration.
	cmd.ExtraFiles = files
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "DYLD_LIBRARY_PATH=" + filepath.Dir(library), "LD_LIBRARY_PATH=" + filepath.Dir(library)}
	cmd.Stderr = os.Stderr

	life, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("create workload lifeline: %w", err)
	}
	defer func() { _ = life.Close() }()

	go func() {
		for {
			stream, err := session.Accept()
			if err != nil {
				return
			}

			go func() {
				c, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "stdio"))
				if err != nil {
					_ = stream.Close()
					return
				}

				workload.Relay(stream, c)
			}()
		}
	}()

	if err := cmd.Run(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("run workload VM: %w", err)
	}

	return nil
}

func forwardGuestChannels(l net.Listener, session *yamux.Session, kind byte) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}

		go func() {
			defer func() { _ = conn.Close() }()

			stream, err := session.Open()
			if err != nil {
				return
			}
			defer func() { _ = stream.Close() }()

			if workload.WriteKind(stream, kind) == nil {
				workload.Relay(conn, stream)
			}
		}()
	}
}
