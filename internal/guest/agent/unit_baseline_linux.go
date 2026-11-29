package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func readImageBaseline(ctx context.Context, systemctl string) (map[string][sha256.Size]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	var (
		baseline map[string][sha256.Size]byte
		err      error
	)

	done := make(chan struct{})
	go func() {
		defer close(done)
		// Exiting without unlocking discards this thread and its private mount namespace.
		runtime.LockOSThread()
		baseline, err = readPrivateUnitImage(ctx, systemctl)
	}()
	<-done

	return baseline, err
}

func readPrivateUnitImage(ctx context.Context, systemctl string) (map[string][sha256.Size]byte, error) {
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		return nil, fmt.Errorf("isolate unit image mounts: %w", err)
	}

	if err := unix.Mount("", "/", "", unix.MS_PRIVATE|unix.MS_REC, ""); err != nil {
		return nil, fmt.Errorf("disable unit image mount propagation: %w", err)
	}

	// A nonrecursive bind in this namespace omits the live overlays and cannot notify PID 1.
	const dir = "/mnt"
	if err := unix.Mount("/", dir, "", unix.MS_BIND, ""); err != nil {
		return nil, fmt.Errorf("open private unit image: %w", err)
	}

	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return nil, fmt.Errorf("inspect unit image: %w", err)
	}

	if stat.Type != unix.EXT4_SUPER_MAGIC || stat.Flags&unix.ST_RDONLY == 0 {
		return nil, errors.New("unit baseline requires the read-only ext4 root image")
	}

	image, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open unit image root: %w", err)
	}
	defer func() { _ = image.Close() }()

	// unit-paths prints the binary's ordered lookup paths without consulting the running manager.
	cmd := exec.CommandContext(ctx, filepath.Join(dir, filepath.Dir(systemctl), "systemd-analyze"), "--system", "unit-paths")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "SYSTEMD_COLORS=0"}
	dirs, err := cmd.Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("query image unit paths: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}

		return nil, fmt.Errorf("query image unit paths: %w", err)
	}

	return imageBaseline(ctx, image.FS(), strings.Split(strings.TrimSpace(string(dirs)), "\n"))
}
