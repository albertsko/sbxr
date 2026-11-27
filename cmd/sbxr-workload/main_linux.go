// Command sbxr-workload starts the OCI task agent as PID 1 in a sibling microVM.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	task "github.com/containerd/containerd/api/runtime/task/v3"
	mountapi "github.com/containerd/nerdbox/api/services/mount/v1"
	"github.com/containerd/nerdbox/pkg/vminit/initd"
	_ "github.com/containerd/nerdbox/plugins/services/bundle"
	_ "github.com/containerd/nerdbox/plugins/services/mount"
	_ "github.com/containerd/nerdbox/plugins/services/system"
	_ "github.com/containerd/nerdbox/plugins/services/transfer"
	_ "github.com/containerd/nerdbox/plugins/vminit/ctrfs"
	_ "github.com/containerd/nerdbox/plugins/vminit/events"
	_ "github.com/containerd/nerdbox/plugins/vminit/socketforward"
	_ "github.com/containerd/nerdbox/plugins/vminit/streaming"
	_ "github.com/containerd/nerdbox/plugins/vminit/task"
	"github.com/containerd/ttrpc"
	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/protocol/workload"
)

const virtiofs = "virtiofs"

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	for _, fs := range []struct{ kind, target string }{{"devtmpfs", "/dev"}, {"proc", "/proc"}, {"sysfs", "/sys"}} {
		if err := unix.Mount(fs.kind, fs.target, fs.kind, 0, ""); err != nil {
			return fmt.Errorf("mount %s: %w", fs.target, err)
		}
	}

	for _, module := range []string{"vmw_vsock_virtio_transport", "tun", "binfmt_misc", virtiofs} {
		cmd := exec.CommandContext(ctx, "/sbin/modprobe", module)

		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("load %s: %w", module, err)
		}
	}

	if err := os.MkdirAll("/binfmt", 0o700); err != nil {
		return fmt.Errorf("prepare emulation mount: %w", err)
	}

	if err := unix.Mount("binfmt_misc", "/binfmt", "binfmt_misc", 0, ""); err != nil {
		return fmt.Errorf("mount image emulation handlers: %w", err)
	}

	registration, err := os.ReadFile("/sbin/emulation.conf")
	if err != nil {
		return fmt.Errorf("read image emulation handler: %w", err)
	}

	if err := os.WriteFile("/binfmt/register", registration, 0o600); err != nil { //nolint:gosec // The initramfs supplies the registration data and the kernel endpoint is fixed.
		return fmt.Errorf("register image emulator: %w", err)
	}

	for _, path := range []string{"/sys", "/proc"} {
		if err := unix.Unmount(path, unix.MNT_DETACH); err != nil {
			return fmt.Errorf("release early mount %s: %w", path, err)
		}
	}

	cid, err := vsock.ContextID()
	if err != nil {
		return fmt.Errorf("resolve workload guest CID: %w", err)
	}

	os.Args = append(os.Args, fmt.Sprintf("-vsock-cid=%d", cid))

	go func() {
		if err := workloadNetwork(ctx); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()

	initd.ExtraServerInterceptors = append(initd.ExtraServerInterceptors, mountRequests)

	if err := initd.Run(ctx); err != nil {
		return fmt.Errorf("run workload task agent: %w", err)
	}

	return nil
}

func mountRequests(ctx context.Context, decode ttrpc.Unmarshaler, _ *ttrpc.UnaryServerInfo, next ttrpc.Method) (any, error) {
	return next(ctx, func(msg any) error {
		if err := decode(msg); err != nil {
			return err
		}

		switch r := msg.(type) {
		case *mountapi.MountAllRequest:
			for _, m := range r.Mounts {
				if err := translateMount(ctx, &m.Type, &m.Source, &m.Options); err != nil {
					return err
				}
			}
		case *task.CreateTaskRequest:
			for _, m := range r.Rootfs {
				if err := translateMount(ctx, &m.Type, &m.Source, &m.Options); err != nil {
					return err
				}
			}
		}

		return nil
	})
}

func translateMount(ctx context.Context, kind, source *string, options *[]string) error {
	if *kind != virtiofs {
		return nil
	}

	tag := *source
	if !filepath.IsLocal(tag) || strings.ContainsRune(tag, '/') {
		return fmt.Errorf("invalid workload share tag %q", tag)
	}

	target := filepath.Join(string(filepath.Separator), "run", "sbxr-mounts", tag)
	if err := os.MkdirAll(target, 0o700); err != nil {
		return fmt.Errorf("prepare workload mount: %w", err)
	}

	conn, err := vsock.DialContext(ctx, vsock.Host, workload.FilesystemPort, nil)
	if err != nil {
		return fmt.Errorf("dial workload filesystem: %w", err)
	}

	if err := workload.WriteString(conn, tag); err != nil {
		_ = conn.Close()
		return fmt.Errorf("open workload export: %w", err)
	}

	transport, err := workload.ReadString(conn)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("select workload mount: %w", err)
	}

	if transport == virtiofs {
		_ = conn.Close()
		return nil
	}

	if transport != "fuse" {
		_ = conn.Close()
		return fmt.Errorf("unexpected workload filesystem %q", transport)
	}

	device, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("open guest FUSE device: %w", err)
	}

	opts := fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0,allow_other,default_permissions,max_read=%d", device.Fd(), workload.FuseMaxWrite)
	if err := unix.Mount("sbxr", target, "fuse.sbxr", 0, opts); err != nil {
		_ = conn.Close()
		_ = device.Close()

		return fmt.Errorf("mount workload filesystem: %w", err)
	}

	go func() {
		defer func() { _ = device.Close(); _ = conn.Close() }()

		if err := workload.RelayFilesystem(conn, device); err != nil {
			fmt.Fprintf(os.Stderr, "filesystem %s: %v\n", tag, err)
		}
	}()

	*kind, *source = "bind", target

	*options = append(*options, "rbind")

	return nil
}
