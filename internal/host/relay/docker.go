// Package relay exposes optional services for a running VM.
package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httputil"
	"os"
	"path/filepath"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
)

// Docker binds the owner's private socket and serves it until ctx ends.
// The caller holds the VM lock, so a leftover socket belongs to a dead owner.
func Docker(ctx context.Context, path string, guests <-chan net.Conn) error {
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("check Docker socket directory: %w", err)
	}

	if dir.Mode().Perm()&0o077 != 0 {
		return errors.New("Docker socket requires a private directory")
	}

	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale Docker socket: %w", err)
		}
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen for Docker clients: %w", err)
	}

	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()

		return fmt.Errorf("protect Docker socket: %w", err)
	}

	context.AfterFunc(ctx, func() { _ = listener.Close() })

	go func() {
		for {
			client, err := listener.AcceptUnix()
			if err != nil {
				return
			}

			go serveDocker(ctx, client, guests)
		}
	}()

	return nil
}

func serveDocker(ctx context.Context, client *net.UnixConn, guests <-chan net.Conn) {
	defer func() { _ = client.Close() }()

	var guest net.Conn

	select {
	case guest = <-guests:
		if guest == nil {
			return
		}
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second):
		return
	}

	defer func() { _ = guest.Close() }()

	stop := context.AfterFunc(ctx, func() {
		_ = client.Close()
		_ = guest.Close()
	})
	defer stop()

	_ = guest.SetDeadline(time.Now().Add(5 * time.Second))

	var req proto.Request

	req.Op = "docker"

	if err := json.NewEncoder(guest).Encode(req); err != nil {
		return
	}

	in := bufio.NewReader(guest)
	line, err := in.ReadSlice('\n')

	var res proto.Response
	if err != nil || json.Unmarshal(line, &res) != nil || res.Error != "" || res.ExitCode != 0 {
		return
	}

	_ = guest.SetDeadline(time.Time{})

	// A zero chunk signals EOF in one direction without closing the vsock.
	done := make(chan struct{})
	go func() {
		defer close(done)

		out := httputil.NewChunkedWriter(guest)
		if _, err := io.Copy(out, client); err != nil || out.Close() != nil {
			_ = guest.Close()
		}
	}()

	if _, err := io.Copy(client, httputil.NewChunkedReader(in)); err != nil || client.CloseWrite() != nil {
		return
	}

	<-done
}
