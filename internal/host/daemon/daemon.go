// Package daemon coordinates local VM starts in a private per-user directory.
package daemon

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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/config"
	"golang.org/x/sys/unix"
)

const (
	socket       = "daemon.sock"
	gate         = "start.lock"
	ownership    = "daemon.lock"
	heartbeat    = time.Second
	handshake    = 5 * time.Second
	maxRequest   = 1 << 20
	drainTimeout = 15 * time.Second
)

// Options contains private settings for one boot only.
type Options struct {
	Agent string
	Env   map[string]string
}

type request struct {
	Name    string
	Options Options
	Inspect bool
	Upgrade string
}

func release(c io.Closer) { _ = c.Close() }

func lock(root *os.Root, name string) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}

	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()

		return nil, fmt.Errorf("lock %s: %w", name, err)
	}

	return file, nil
}

func retry(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for daemon: %w", ctx.Err())
	case <-time.After(20 * time.Millisecond):
		return nil
	}
}

func launchEnv() []string {
	env := []string{}

	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME", "PATH", "USER", "LOGNAME", "TMPDIR", "LANG", "LANGUAGE",
			"LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME", "__CF_USER_TEXT_ENCODING":
			env = append(env, entry)
		default:
			if strings.HasPrefix(key, "XDG_") {
				env = append(env, entry)
			}
		}
	}

	return env
}

func launch(ctx context.Context, dir string) error {
	// A missing socket alone does not mean the daemon has exited.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open daemon directory: %w", err)
	}
	defer release(root)

	owner, err := lock(root, ownership)
	if err != nil {
		return err
	}

	release(owner) // The caller holds the launch gate until the new daemon responds.

	path, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate sbxr: %w", err)
	}

	// The daemon must outlive the requesting CLI and its terminal.
	cmd := exec.CommandContext(context.Background(), path, "_owner", "--daemon")
	cmd.Env = launchEnv()
	cmd.SysProcAttr = new(syscall.SysProcAttr)
	cmd.SysProcAttr.Setsid = true

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("launch daemon: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch daemon: %w", err)
	}

	go func() { _ = cmd.Wait() }()

	return nil
}

func enter(ctx context.Context, dir string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open daemon directory: %w", err)
	}
	defer release(root)

	for {
		file, err := lock(root, gate)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return file, err
		}

		if err := retry(ctx); err != nil {
			return nil, err
		}
	}
}

func connect(ctx context.Context, dir string, upgrade bool) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	file, err := enter(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer release(file)

	if upgrade && fullVersion(Version) != "" {
		if err := replaceOlder(ctx, dir); err != nil {
			return nil, err
		}
	}

	return dialOrLaunch(ctx, dir)
}

func dialOrLaunch(ctx context.Context, dir string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshake)
	defer cancel()

	var dialer net.Dialer

	for spawned := false; ; spawned = true {
		conn, err := dialer.DialContext(ctx, "unix", filepath.Join(dir, socket))
		if err == nil {
			// Keep the gate until Serve has accepted the connection.
			if err := greet(ctx, conn); err != nil {
				_ = conn.Close()

				return nil, err
			}

			return conn, nil
		}

		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, unix.ECONNREFUSED) {
			return nil, fmt.Errorf("connect to daemon: %w", err)
		}

		if !spawned {
			if err := launch(ctx, dir); err != nil {
				return nil, err
			}
		}

		if err := retry(ctx); err != nil {
			return nil, err
		}
	}
}

// Maintain keeps a daemon available for a live owner until ctx is canceled.
// Closing after the greeting checks liveness without submitting a start.
func Maintain(ctx context.Context, dir string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(heartbeat):
			conn, err := connect(ctx, dir, false)
			if err == nil {
				release(conn)
			}
		}
	}
}

func greet(ctx context.Context, conn net.Conn) error {
	stop := context.AfterFunc(ctx, func() { release(conn) })
	defer stop()

	var greeting [1]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil {
		return fmt.Errorf("read daemon greeting: %w", err)
	}

	if greeting[0] != 1 {
		return errors.New("invalid daemon greeting")
	}

	return nil
}

// Start asks the daemon to boot name, launching it if needed.
func Start(ctx context.Context, dir, name string, opts ...Options) error {
	if err := config.ValidateName(name); err != nil {
		return fmt.Errorf("start: %w", err)
	}

	var req request

	req.Name = name

	if len(opts) > 1 {
		return errors.New("start accepts at most one set of options")
	}

	if len(opts) == 1 {
		req.Options = opts[0]
	}

	data, err := json.Marshal(req)
	if err != nil {
		return errors.New("cannot encode start request")
	}

	if len(data) > maxRequest {
		return errors.New("start request exceeds 1 MiB")
	}

	conn, err := connect(ctx, dir, true)
	if err != nil {
		return err
	}
	defer release(conn)

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if _, err := conn.Write(data); err != nil {
		return fmt.Errorf("request start: %w", err)
	}

	var message string
	if err := json.NewDecoder(conn).Decode(&message); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("wait for start: %w", ctx.Err())
		}

		return fmt.Errorf("read start result: %w", err)
	}

	if message != "" {
		return errors.New(message)
	}

	return nil
}

type queue struct {
	mu          sync.Mutex
	pending     map[string]bool
	serial      sync.Mutex
	workers     sync.WaitGroup
	replacement net.Conn
	exiting     *os.File
}

func (q *queue) idle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	return len(q.pending) == 0
}

func (q *queue) accept(ctx, boots context.Context, conn net.Conn, start func(context.Context, string, Options) error) {
	if conn.SetDeadline(time.Now().Add(handshake)) != nil {
		_ = conn.Close()
		return
	}

	if _, err := conn.Write([]byte{1}); err != nil {
		_ = conn.Close()
		return
	}

	var req request
	if json.NewDecoder(io.LimitReader(conn, maxRequest)).Decode(&req) != nil || ctx.Err() != nil {
		release(conn)
		return
	}

	if req.Inspect {
		_ = json.NewEncoder(conn).Encode(Version)
		release(conn)

		return
	}

	if req.Upgrade != "" && newer(req.Upgrade, Version) {
		q.replacement = conn
		return
	}

	if config.ValidateName(req.Name) != nil || conn.SetDeadline(time.Time{}) != nil {
		_ = conn.Close()
		return
	}

	name := req.Name

	q.mu.Lock()
	if q.pending[name] {
		q.mu.Unlock()

		_ = json.NewEncoder(conn).Encode(name + " is already starting")
		_ = conn.Close()

		return
	}

	q.pending[name] = true
	q.mu.Unlock()

	q.workers.Go(func() {
		defer release(conn)

		q.serial.Lock()

		err := boots.Err()
		if err == nil {
			err = start(boots, name, req.Options)
		}
		q.serial.Unlock()

		q.mu.Lock()
		delete(q.pending, name)
		q.mu.Unlock()

		var message string
		if err != nil {
			message = err.Error()
		}

		_ = json.NewEncoder(conn).Encode(message)
	})
}

func (q *queue) drain(ctx context.Context) error {
	done := make(chan struct{})

	go func() {
		q.workers.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}

	select {
	case <-done:
		return nil
	case <-time.After(drainTimeout):
		return errors.New("timed out draining daemon starts")
	}
}

// Serve serializes starts until idle, replacement, or shutdown. Cancel ctx on SIGTERM.
func Serve(ctx context.Context, dir string, start func(context.Context, string, Options) error, active func() bool, shutdown func(context.Context) error) error {
	var q queue

	// Acknowledge replacement only after releasing both the listener and daemon.lock.
	defer func() {
		if q.replacement != nil {
			_ = q.replacement.SetWriteDeadline(time.Now().Add(handshake))
			_ = json.NewEncoder(q.replacement).Encode(ctx.Err() == nil)
			release(q.replacement)
		}
	}()

	// On idle exit, release the gate last so the next launcher can take daemon.lock.
	defer func() {
		if q.exiting != nil {
			release(q.exiting)
		}
	}()

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open daemon directory: %w", err)
	}
	defer release(root)

	owner, err := lock(root, ownership)
	if err != nil {
		return err
	}
	defer release(owner)

	if err := root.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale daemon socket: %w", err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, socket), Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen for starts: %w", err)
	}

	q.pending = make(map[string]bool)

	boots, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	err = q.listen(ctx, boots, listener, root, start, active)
	release(listener)

	err = errors.Join(err, q.drain(ctx))
	if ctx.Err() != nil && shutdown != nil {
		// Retain daemon.lock so owner heartbeats cannot launch a replacement
		// while shutdown is still stopping VMs.
		return errors.Join(err, shutdown(context.WithoutCancel(ctx)))
	}

	return err
}

func (q *queue) listen(ctx, boots context.Context, listener *net.UnixListener, root *os.Root, start func(context.Context, string, Options) error, active func() bool) error {
	for ctx.Err() == nil && q.replacement == nil {
		if err := listener.SetDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
			return fmt.Errorf("set daemon deadline: %w", err)
		}

		conn, err := listener.Accept()
		if err == nil {
			q.accept(ctx, boots, conn, start)
			continue
		}

		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("accept start: %w", err)
		}

		if !q.idle() || active() {
			continue
		}

		q.exiting, err = lock(root, gate)
		if errors.Is(err, unix.EWOULDBLOCK) {
			continue
		}

		return err
	}

	return nil
}
