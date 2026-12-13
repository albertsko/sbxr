package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/host/backup"
	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/credential"
	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/host/relay"
	"github.com/albertsko/sbxr/internal/host/session"
	"github.com/albertsko/sbxr/internal/proto"
)

const ownerCommand = "_owner"

// Run handles commands that require installation or live owner access.
func Run(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) (int, error) {
	if len(args) == 0 {
		return 1, errors.New("missing command")
	}

	store, err := config.Open()
	if err != nil {
		return 1, fmt.Errorf("resolve configuration: %w", err)
	}

	m := manager{store: store, dir: endpointDir(store.State)}

	command, args := args[0], args[1:]
	switch command {
	case "doctor":
		return 0, m.doctor(ctx, args, out)
	case "export", "import":
		return 0, m.transfer(ctx, command, args, out)
	case "add":
		return 0, add(ctx, store, args, in, out)
	case "cred":
		if err := credential.Run(ctx, store, args, out); err != nil {
			return 1, fmt.Errorf("credentials: %w", err)
		}

		return 0, nil
	case "rm":
		if len(args) != 1 {
			return 1, errors.New("usage: sbxr rm NAME")
		}

		if err := store.Remove(args[0]); err != nil {
			return 1, fmt.Errorf("remove: %w", err)
		}

		return 0, nil
	case ownerCommand, "start":
		return 0, m.coordinate(ctx, command, args, in, out)
	case proto.OpStop, proto.OpExec, "sh":
		return m.live(ctx, command, args, in, out, diag)
	default:
		return 1, fmt.Errorf("unknown command: %s", command)
	}
}

func (m manager) transfer(ctx context.Context, command string, args []string, out io.Writer) error {
	if command == "import" {
		if len(args) != 2 {
			return errors.New("usage: sbxr import FILE NEW_NAME")
		}

		dropped, err := backup.Import(ctx, m.store, args[0], args[1])
		if err != nil {
			return fmt.Errorf("import: %w", err)
		}

		if len(dropped) > 0 {
			_, _ = fmt.Fprintln(out, "Dropped credentials for:", strings.Join(dropped, ", "))
		}

		return nil
	}

	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: sbxr export [NAME] FILE")
	}

	name, err := m.resolve(args[:len(args)-1])
	if err != nil {
		return err
	}

	if err := backup.Export(ctx, m.store, name, args[len(args)-1]); err != nil {
		return fmt.Errorf("export: %w", err)
	}

	return nil
}

func (m manager) coordinate(ctx context.Context, command string, args []string, in io.Reader, out io.Writer) error {
	if err := ensurePrivate(m.dir); err != nil {
		return err
	}

	if command == ownerCommand && slices.Equal(args, []string{"--login"}) {
		return m.login(ctx)
	}

	if command == ownerCommand && slices.Equal(args, []string{"--daemon"}) {
		return m.coordinateStarts(ctx)
	}

	var options daemon.Options

	if i := slices.Index(args, "--ssh-agent"); i >= 0 && command == "start" {
		args = slices.Delete(args, i, i+1)

		options.Agent = os.Getenv("SSH_AUTH_SOCK")
		if err := relay.CheckAgent(options.Agent); err != nil {
			return fmt.Errorf("SSH agent: %w", err)
		}
	}

	name, err := m.resolve(args)
	if err != nil {
		return err
	}

	if command == ownerCommand {
		if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&options); err != nil {
			return errors.New("missing or invalid private boot options")
		}

		return m.boot(name, out, options)
	}

	options.Env, err = credential.Capture(m.store, name)
	if err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}

	if err := daemon.Start(ctx, m.dir, name, options); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}

	return nil
}

func (m manager) resolve(args []string) (string, error) {
	var name string

	switch len(args) {
	case 0:
	case 1:
		name = args[0]
	default:
		return "", errors.New("expected at most one VM name")
	}

	resolved, err := m.store.Resolve(name)
	if err != nil {
		return "", fmt.Errorf("select VM: %w", err)
	}

	return resolved, nil
}

func request(command string, args []string) (proto.Request, []string, error) {
	var req proto.Request

	req.Op = command

	switch command {
	case "sh":
		req.Op, req.Args = proto.OpExec, []string{"/bin/sh"}
	case proto.OpExec:
		i := slices.Index(args, "--")
		if i < 0 || i > 1 || i+1 == len(args) {
			return req, nil, errors.New("usage: sbxr exec [NAME] -- COMMAND [ARG ...]")
		}

		req.Args, args = args[i+1:], args[:i]
	case proto.OpStop:
		if i := slices.Index(args, "--force"); i >= 0 {
			req.Op = "force"
			args = slices.Delete(args, i, i+1)
		}
	}

	return req, args, nil
}

func (m manager) live(ctx context.Context, command string, args []string, in io.Reader, out, diag io.Writer) (int, error) {
	req, names, err := request(command, args)
	if err != nil {
		return 1, err
	}

	name, err := m.resolve(names)
	if err != nil {
		return 1, err
	}

	if err := ensurePrivate(m.dir); err != nil {
		return 1, err
	}

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", endpoint(m.dir, name))
	if err != nil {
		return 1, fmt.Errorf("cannot reach %s, check sbxr status %s: %w", name, name, err)
	}

	if command != proto.OpStop {
		code, err := session.Run(ctx, conn, req.Args, in, out, diag)
		if err != nil {
			return 1, fmt.Errorf("guest session: %w", err)
		}

		return code, nil
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err = exchange(conn, req)

	return 0, m.waitStopped(ctx, name, err)
}

func (m manager) waitStopped(ctx context.Context, name string, cause error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		running, err := m.store.Running(name)
		if err != nil {
			return fmt.Errorf("check shutdown: %w", err)
		}

		if !running {
			return nil
		}

		select {
		case <-ctx.Done():
			return errors.Join(fmt.Errorf("waiting for %s to stop: %w", name, ctx.Err()), cause)
		case <-ticker.C:
		}
	}
}
