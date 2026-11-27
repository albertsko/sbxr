package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/protocol/stream"

	"github.com/albertsko/sbxr/internal/host/egress"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/protocol"
)

type machine struct {
	portErrors []string
	gateway    *egress.Gateway
	paths      Paths
	params     protocol.Params
	mu         sync.Mutex
	worker     *exec.Cmd
	reclaimed  bool
	active     int
	last       time.Time
	stopping   <-chan struct{}
	done       chan struct{}
	ready      chan struct{}
}

func (m *machine) status() protocol.Host {
	m.mu.Lock()
	defer m.mu.Unlock()

	dir := filepath.Join(m.paths.State, m.params.Name)

	var used int64

	for _, name := range []string{"os/root.raw", "data.raw"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				used += st.Blocks * 512
			}
		}
	}

	current, _ := revision(filepath.Join(dir, "os"))
	latest, _ := revision(filepath.Join(m.paths.Bin, "runtime"))

	var resident int64

	if m.worker != nil {
		b, err := exec.CommandContext(context.Background(), "ps", "-o", "rss=", "-p", strconv.Itoa(m.worker.Process.Pid)).Output() //nolint:gosec // PID comes from the supervised child.
		if err == nil {
			resident, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		}
	}

	return protocol.Host{PortErrors: m.portErrors, Params: m.params, Socket: filepath.Join(m.paths.Run, m.params.Name+".docker"), Running: m.worker != nil, Update: current != "" && latest != "" && current != latest, DiskBytes: used, ResidentKiB: resident, Audit: ""}
}

func (m *machine) serve(ctx context.Context, l net.Listener) {
	defer func() { _ = l.Close() }()

	go func() { <-ctx.Done(); _ = l.Close() }()

	for {
		c, err := l.Accept()
		if err != nil {
			return
		}

		go m.forward(ctx, c)
	}
}

func (m *machine) start(ctx context.Context, backend string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if done := m.stopping; done != nil {
		m.mu.Unlock()

		select {
		case <-done:
		case <-ctx.Done():
			m.mu.Lock()
			return errStopping
		case <-time.After(time.Minute):
			m.mu.Lock()
			return errStopping
		}

		m.mu.Lock()
	}

	if m.worker != nil {
		return nil
	}

	for _, path := range []string{backend, filepath.Join(m.paths.Run, m.params.Name+".ports")} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove stale worker socket: %w", err)
		}
	}

	if err := checkShares(m.params.Shares, m.paths.State); err != nil {
		return err
	}

	assets := filepath.Join(m.paths.Bin, "runtime")

	lib := "libkrun.so"
	if runtime.GOOS == darwin {
		lib = "libkrun.dylib"
	}

	dir := filepath.Join(m.paths.State, m.params.Name)
	cmd := exec.CommandContext(ctx, filepath.Join(m.paths.Bin, "sbxr-vmm"), //nolint:gosec // The worker is installed beside the running binary.
		"-library", filepath.Join(assets, lib), "-kernel", filepath.Join(dir, "os", "kernel"), "-initrd", filepath.Join(dir, "os", "initrd"),
		"-disk", filepath.Join(dir, "os", "root.raw"), "-data", filepath.Join(dir, "data.raw"), "-console", filepath.Join(dir, "console.log"), "-socket", backend, "-ports", filepath.Join(m.paths.Run, m.params.Name+".ports"), "-egress", filepath.Join(m.paths.Run, m.params.Name+".egress"),
		"-cpus", strconv.Itoa(int(m.params.CPUs)), "-memory", strconv.FormatUint(uint64(m.params.Memory), 10))
	cmd.Args = append(cmd.Args, "-config", filepath.Join(dir, "host.json"))

	cmd.Env = []string{"PATH=/usr/bin:/bin", "DYLD_LIBRARY_PATH=" + assets, "LD_LIBRARY_PATH=" + assets}
	if runtime.GOOS == darwin {
		// libkrun frees its kernel image buffer after boot; release that large allocation to macOS.
		cmd.Env = append(cmd.Env, "MallocLargeCache=0")
	}

	cmd.Dir = dir

	life, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("create worker lifeline: %w", err)
	}

	cmd.Args = append(cmd.Args, "-supervised")

	networkCtx, stopNetwork := context.WithCancel(ctx)

	if _, err := os.Stat(filepath.Join(dir, "os", "workload.initrd")); err == nil {
		path := filepath.Join(m.paths.Run, m.params.Name+".workloads")

		broker, err := listen(path)
		if err != nil {
			stopNetwork()

			_ = life.Close()

			return err
		}

		cmd.Args = append(cmd.Args, "-workloads", path)

		roots, err := openProjects(m.params.Shares)
		if err != nil {
			_ = broker.Close()

			stopNetwork()

			_ = life.Close()

			return err
		}

		go serveWorkloads(networkCtx, broker, filepath.Join(assets, lib), roots, m.paths, m.params)
	}

	nic, err := network.Start(networkCtx, m.gateway.Flow)
	if err != nil {
		stopNetwork()

		_ = life.Close()

		return fmt.Errorf("start host network: %w", err)
	}

	defer func() { _ = nic.Close() }()

	cmd.ExtraFiles = []*os.File{nic}

	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		stopNetwork()

		_ = life.Close()

		return fmt.Errorf("start VM worker: %w", err)
	}

	done := make(chan struct{})
	m.done = done
	m.reclaimed = false
	m.last = time.Now()

	m.worker = cmd
	ready := make(chan struct{})
	m.ready = ready

	go func() {
		if err := waitDocker(networkCtx, backend); err != nil {
			if networkCtx.Err() == nil {
				log.Printf("host %s: %v", m.params.Name, err)

				_ = cmd.Process.Kill()
			}

			return
		}

		close(ready)
		m.monitor(networkCtx, done)
	}()
	go func() {
		err := cmd.Wait()

		stopNetwork()

		if err != nil {
			log.Printf("host %s worker stopped: %v", m.params.Name, err)
		}

		m.mu.Lock()
		defer m.mu.Unlock()

		_ = life.Close()
		m.worker = nil
		m.portErrors = nil
		m.stopping = nil

		close(done)
	}()

	return nil
}

func (m *machine) forward(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()

	m.activity(1)
	defer m.activity(-1)

	backend := filepath.Join(m.paths.Run, m.params.Name+".vm")
	if err := m.start(ctx, backend); err != nil {
		log.Print(err)
		return
	}
	// libkrun binds its socket before systemd starts the guest service.
	m.mu.Lock()
	ready, done := m.ready, m.done
	m.mu.Unlock()

	select {
	case <-ctx.Done():
		return
	case <-done:
		return
	case <-ready:
	}

	var d net.Dialer

	b, err := d.DialContext(ctx, "unix", backend)
	if err != nil {
		log.Print(err)
		return
	}
	defer func() { _ = b.Close() }()

	bridge(c, b)
}

func waitDocker(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	var d net.Dialer
	for {
		c, err := d.DialContext(ctx, "unix", path)
		if err == nil {
			err = c.SetDeadline(time.Now().Add(5 * time.Second))
			if err == nil {
				err = stream.Send(c, strings.NewReader("GET /_ping HTTP/1.0\r\nHost: docker\r\n\r\n"))
			}

			buf := make([]byte, len("HTTP/1.1 200"))
			if err == nil {
				_, err = io.ReadFull(c, buf)
			}

			_ = c.Close()

			if err == nil && (string(buf) == "HTTP/1.1 200" || string(buf) == "HTTP/1.0 200") {
				return nil
			}
		}

		select {
		case <-ctx.Done():
			return errors.New("guest Docker service did not become ready before timeout")
		case <-time.After(250 * time.Millisecond):
		}
	}
}
