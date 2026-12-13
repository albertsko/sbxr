package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"
)

// Version is the host build version. Set it before starting daemon operations.
var Version string

func fullVersion(s string) string {
	v := "v" + strings.TrimPrefix(s, "v")
	core, _, _ := strings.Cut(v, "-")

	core, _, _ = strings.Cut(core, "+")
	if strings.Count(core, ".") != 2 || !semver.IsValid(v) {
		return ""
	}

	return v
}

func newer(candidate, running string) bool {
	a, b := fullVersion(candidate), fullVersion(running)

	return a != "" && b != "" && semver.Compare(a, b) > 0
}

// Inspect returns the running daemon's version without launching or replacing it.
func Inspect(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, handshake)
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", filepath.Join(dir, socket))
	if err != nil {
		return "", fmt.Errorf("inspect daemon: %w", err)
	}
	defer release(conn)

	if err := greet(ctx, conn); err != nil {
		return "", err
	}

	var req request

	req.Inspect = true

	var version string
	if err := control(ctx, conn, req, &version); err != nil {
		return "", err
	}

	return version, nil
}

// The launch gate keeps other clients from starting or replacing a daemon mid-drain.
func replaceOlder(ctx context.Context, dir string) error {
	version, err := Inspect(ctx, dir)
	if err != nil || !newer(Version, version) {
		// Unversioned daemons and missing sockets use the normal start path.
		return nil
	}

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", filepath.Join(dir, socket))
	if err != nil {
		return fmt.Errorf("contact old daemon: %w", err)
	}
	defer release(conn)

	if err := greet(ctx, conn); err != nil {
		return err
	}

	var req request

	req.Upgrade = Version

	var drained bool
	if err := control(ctx, conn, req, &drained); err != nil {
		return err
	}

	if !drained {
		return errors.New("daemon is shutting down")
	}

	return nil
}

func control(ctx context.Context, conn net.Conn, req request, result any) error {
	stop := context.AfterFunc(ctx, func() { release(conn) })
	defer stop()

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return fmt.Errorf("send daemon request: %w", err)
	}

	if err := json.NewDecoder(io.LimitReader(conn, maxRequest)).Decode(result); err != nil {
		return fmt.Errorf("read daemon response: %w", err)
	}

	return nil
}
