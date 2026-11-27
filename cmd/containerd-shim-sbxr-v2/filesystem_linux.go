package main

import (
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/protocol/workload"
)

// serveExport runs in its own process rooted at exactly one engine-side export.
func serveExport(path string, readOnly bool) error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("isolate export mounts: %w", err)
	}

	if err := unix.Mount(path, path, "", unix.MS_REC|unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind export root: %w", err)
	}

	flags := uint64(unix.MOUNT_ATTR_NODEV | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NOEXEC)
	if readOnly {
		flags |= unix.MOUNT_ATTR_RDONLY
	}

	var attr unix.MountAttr

	attr.Attr_set = flags
	if err := unix.MountSetattr(unix.AT_FDCWD, path, unix.AT_RECURSIVE, &attr); err != nil {
		return fmt.Errorf("restrict export mount: %w", err)
	}

	if err := os.Chdir(path); err != nil {
		return fmt.Errorf("enter workload export: %w", err)
	}

	if err := syscall.Chroot("."); err != nil {
		return fmt.Errorf("confine workload export: %w", err)
	}

	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("enter export root: %w", err)
	}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("restrict export process: %w", err)
	}

	root, err := fs.NewLoopbackRoot("/")
	if err != nil {
		return fmt.Errorf("open export root: %w", err)
	}

	zero := time.Duration(0)
	options := &fs.Options{NullPermissions: true, EntryTimeout: &zero, AttrTimeout: &zero, NegativeTimeout: &zero}
	options.MountOptions = fuse.MountOptions{MaxWrite: workload.FuseMaxWrite, EnableLocks: true, DisableSplice: true, DisabledCapabilities: fuse.CAP_PASSTHROUGH}

	server, err := fuse.NewServer(fs.NewNodeFS(root, options), "/dev/fd/3", &options.MountOptions)
	if err != nil {
		return fmt.Errorf("create filesystem server: %w", err)
	}

	server.Serve()

	return nil
}
