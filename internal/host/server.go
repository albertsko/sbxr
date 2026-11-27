package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/egress"
	"github.com/albertsko/sbxr/internal/protocol"
)

// Daemon owns the control socket, host listeners, and VM workers.
type Daemon struct {
	paths Paths
	mu    sync.Mutex
	hosts map[string]*machine
}

var hostName = regexp.MustCompile("^[a-z][a-z0-9-]{0,31}$")

// Serve holds the per-user lock until all workers have stopped.
func Serve(ctx context.Context, p Paths, endpoint string, wait bool) error {
	lock, err := os.OpenFile(filepath.Join(p.Run, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon lock: %w", err)
	}
	defer func() { _ = lock.Close() }()

	if err := acquire(ctx, lock, wait); err != nil {
		return err
	}

	if err := os.MkdirAll(p.State, 0o700); err != nil {
		return fmt.Errorf("create host directory: %w", err)
	}

	d := Daemon{mu: sync.Mutex{}, paths: p, hosts: make(map[string]*machine)}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := d.telemetry(ctx, endpoint); err != nil {
		return err
	}

	entries, err := os.ReadDir(p.State)
	if err != nil {
		return fmt.Errorf("read hosts: %w", err)
	}

	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}

		if !hostName.MatchString(e.Name()) {
			return fmt.Errorf("invalid host directory %q", e.Name())
		}

		b, err := os.ReadFile(filepath.Join(p.State, e.Name(), "host.json"))
		if err != nil {
			return fmt.Errorf("read host config: %w", err)
		}

		var params protocol.Params
		if err := json.Unmarshal(b, &params); err != nil {
			return fmt.Errorf("decode host config: %w", err)
		}

		if err := validate(params); err != nil {
			return err
		}

		if params.IdleSeconds == 0 {
			params.IdleSeconds = 300
		}

		if params.Name != e.Name() {
			return fmt.Errorf("host directory disagrees with name %q", params.Name)
		}

		if _, err := d.attach(ctx, params); err != nil {
			return err
		}
	}

	l, err := listen(p.Control())
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()

	go func() { <-ctx.Done(); _ = l.Close() }()

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		c, err := l.Accept()

		if ctx.Err() != nil {
			return nil
		}

		if err != nil {
			return fmt.Errorf("accept RPC: %w", err)
		}

		wg.Go(func() { d.handle(ctx, c) })
	}
}

func acquire(ctx context.Context, lock *os.File, wait bool) error {
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if !wait || !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("lock daemon: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for daemon: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

func listen(path string) (net.Listener, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("clear old socket: %w", err)
	}

	l, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}

	return l, nil
}

func (d *Daemon) handle(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()

	if err := c.SetDeadline(time.Now().Add(3 * time.Minute)); err != nil {
		return
	}

	var req protocol.Request

	response := protocol.Response{Result: nil, Error: nil, Version: "2.0", ID: json.RawMessage("null")}

	err := json.NewDecoder(io.LimitReader(c, 1<<16)).Decode(&req)
	if errors.Is(err, io.EOF) {
		return
	}

	switch {
	case err != nil:
		response.Error = &protocol.Error{Code: -32700, Message: "invalid JSON"}
	case req.Version != "2.0" || len(req.ID) == 0:
		response.Error = &protocol.Error{Code: -32600, Message: "invalid JSON-RPC 2.0 request"}
	default:
		response.ID = req.ID

		d.mu.Lock()
		result, rpcErr := d.dispatch(ctx, req)
		d.mu.Unlock()

		if rpcErr != nil {
			response.Error = rpcErr
		} else {
			response.Result = &result
		}
	}

	if err := json.NewEncoder(c).Encode(response); err != nil {
		log.Printf("write response: %v", err)
	}
}

func (d *Daemon) dispatch(ctx context.Context, r protocol.Request) ([]protocol.Host, *protocol.Error) {
	switch r.Method {
	case "host.list":
		hosts := make([]protocol.Host, 0, len(d.hosts))
		for _, m := range d.hosts {
			hosts = append(hosts, m.status())
		}

		slices.SortFunc(hosts, func(a, b protocol.Host) int { return strings.Compare(a.Name, b.Name) })

		return hosts, nil
	case "host.audit", "host.upgrade", "host.stop", "host.configure":
		m := d.hosts[r.Params.Name]
		if m == nil {
			return nil, &protocol.Error{Code: -32602, Message: "unknown host VM"}
		}

		var (
			err   error
			audit string
		)

		switch r.Method {
		case "host.configure":
			err = m.configure(r.Params)
		case "host.upgrade":
			err = m.upgrade(ctx)
		case "host.stop":
			err = m.stop(ctx)
		case "host.audit":
			audit, err = auditTail(filepath.Join(d.paths.State, m.params.Name))
		}

		if err != nil {
			return nil, &protocol.Error{Code: -32000, Message: err.Error()}
		}

		h := m.status()
		h.Audit = audit

		return []protocol.Host{h}, nil
	case "host.create":
		h, err := d.create(ctx, r.Params)
		if err != nil {
			return nil, &protocol.Error{Code: -32000, Message: err.Error()}
		}

		return []protocol.Host{h}, nil
	default:
		return nil, &protocol.Error{Code: -32601, Message: "unknown method"}
	}
}

func validate(p protocol.Params) error {
	if !hostName.MatchString(p.Name) {
		return errors.New("host name must match [a-z][a-z0-9-]{0,31}")
	}

	if p.CPUs == 0 || p.Memory < 256 || p.Memory > 1<<22 {
		return errors.New("set at least one CPU and 256 to 4194304 MiB of RAM")
	}

	return nil
}

func (d *Daemon) create(ctx context.Context, p protocol.Params) (protocol.Host, error) {
	if err := validate(p); err != nil {
		return protocol.Host{}, err
	}

	if err := checkShares(p.Shares, d.paths.State); err != nil {
		return protocol.Host{}, err
	}

	if m := d.hosts[p.Name]; m != nil {
		if !reflect.DeepEqual(m.params, p) {
			return protocol.Host{}, errors.New("host already exists with different resources")
		}

		return m.status(), nil
	}

	tmp, err := os.MkdirTemp(d.paths.State, ".create-")
	if err != nil {
		return protocol.Host{}, fmt.Errorf("prepare host: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	assets := filepath.Join(d.paths.Bin, "runtime")
	if err := assignPortRange(d.paths.State, tmp, p.Name); err != nil {
		return protocol.Host{}, err
	}

	if err := installOS(tmp, assets); err != nil {
		return protocol.Host{}, err
	}

	if err := expandDisk(filepath.Join(assets, "data.raw.gz"), filepath.Join(tmp, "data.raw")); err != nil {
		return protocol.Host{}, err
	}

	if err := egress.Initialize(tmp); err != nil {
		return protocol.Host{}, fmt.Errorf("prepare host egress: %w", err)
	}

	b, err := json.Marshal(p)
	if err != nil {
		return protocol.Host{}, fmt.Errorf("encode host config: %w", err)
	}

	if err := os.WriteFile(filepath.Join(tmp, "host.json"), b, 0o600); err != nil {
		return protocol.Host{}, fmt.Errorf("save host config: %w", err)
	}

	if err := os.Rename(tmp, filepath.Join(d.paths.State, p.Name)); err != nil {
		return protocol.Host{}, fmt.Errorf("install host: %w", err)
	}

	return d.attach(ctx, p)
}

func (d *Daemon) attach(ctx context.Context, p protocol.Params) (protocol.Host, error) {
	if err := assignPortRange(d.paths.State, filepath.Join(d.paths.State, p.Name), p.Name); err != nil {
		return protocol.Host{}, err
	}

	gateway, err := egress.Open(filepath.Join(d.paths.State, p.Name))
	if err != nil {
		return protocol.Host{}, fmt.Errorf("load host egress: %w", err)
	}

	m := &machine{portErrors: nil, ready: nil, gateway: gateway, reclaimed: false, active: 0, last: time.Time{}, done: nil, stopping: nil, mu: sync.Mutex{}, worker: nil, paths: d.paths, params: p}

	l, err := listen(m.status().Socket)
	if err != nil {
		return protocol.Host{}, err
	}

	proxy, err := listen(filepath.Join(d.paths.Run, p.Name+".egress"))
	if err != nil {
		_ = l.Close()
		return protocol.Host{}, err
	}

	go func() {
		defer func() { _ = proxy.Close() }()

		if err := gateway.Serve(ctx, proxy); err != nil {
			log.Printf("host %s egress: %v", p.Name, err)
		}
	}()

	d.hosts[p.Name] = m
	go m.serve(ctx, l)

	return m.status(), nil
}
