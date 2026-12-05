package dockerproxy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"strconv"
)

// ListenUnix creates the proxy-owned Docker socket with mode 0660 and group ownership.
func ListenUnix(ctx context.Context, path string, group string) (net.Listener, error) {
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on Docker proxy socket %s: %w", path, err)
	}

	cleanup := func() {
		_ = listener.Close()
		_ = os.Remove(path)
	}

	// #nosec G302 -- Docker's socket contract requires group read/write access.
	if err := os.Chmod(
		path,
		0o660,
	); err != nil {
		cleanup()

		return nil, fmt.Errorf("set Docker proxy socket mode: %w", err)
	}

	dockerGroup, err := user.LookupGroup(group)
	if err != nil {
		cleanup()

		return nil, fmt.Errorf("look up Docker proxy socket group %q: %w", group, err)
	}

	groupID, err := strconv.Atoi(dockerGroup.Gid)
	if err != nil {
		cleanup()

		return nil, fmt.Errorf("parse Docker proxy socket group ID %q: %w", dockerGroup.Gid, err)
	}

	if err := os.Chown(path, -1, groupID); err != nil {
		cleanup()

		return nil, fmt.Errorf("set Docker proxy socket group: %w", err)
	}

	if unixListener, ok := listener.(*net.UnixListener); ok {
		unixListener.SetUnlinkOnClose(true)
	}

	return listener, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect Docker proxy socket %s: %w", path, err)
	}

	if info.Mode().Type() != os.ModeSocket {
		return fmt.Errorf("refuse to replace non-socket Docker proxy path %s", path)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale Docker proxy socket %s: %w", path, err)
	}

	return nil
}
