package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/credential"
	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/host/relay"
	"github.com/albertsko/sbxr/internal/host/vm"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/pkg/debug"
)

var errRepair = errors.New("workload launch failed, VM is available for repair with sbxr exec")

const linuxHost = runtime.GOOS == "linux"

type manager struct {
	store config.Store
	dir   string
}

func (m manager) active() bool {
	names, err := m.store.List()
	if err != nil {
		return true
	}

	for _, name := range names {
		running, err := m.store.Running(name)
		if err != nil || running {
			return true
		}
	}

	return false
}

func (m manager) start(ctx context.Context, name string, options daemon.Options) error {
	if err := config.ValidateName(name); err != nil {
		return fmt.Errorf("start: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate owner: %w", err)
	}

	// A successful owner must outlive the daemon and the start request.
	cmd := exec.CommandContext(context.Background(), exe, ownerCommand, name)

	data, err := json.Marshal(options)
	if err != nil {
		return fmt.Errorf("encode start options: %w", err)
	}

	cmd.Stdin = bytes.NewReader(data)
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	cmd.SysProcAttr.Setsid = true

	r, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open readiness pipe: %w", err)
	}

	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch owner: %w", err)
	}

	ready := make(chan error, 1)

	go func() {
		err := awaitBoot(r)
		if err != nil && !errors.Is(err, errRepair) {
			_ = r.Close()

			waitErr := cmd.Wait()
			ready <- errors.Join(err, waitErr)

			return
		}

		ready <- err

		_, _ = io.Copy(io.Discard, r)
		_ = r.Close()
		_ = cmd.Wait()
	}()

	bootTimeout := 30 * time.Second
	if linuxHost {
		// Cold boots of the default 64 GiB VM can exceed 30 seconds on nested KVM.
		bootTimeout = 90 * time.Second
	}

	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		return fmt.Errorf("start %s: %w", name, ctx.Err())
	case <-time.After(bootTimeout):
		_ = cmd.Process.Kill()
		return fmt.Errorf("boot timed out, inspect sbxr logs %s", name)
	}
}

func awaitBoot(r io.Reader) error {
	scanner := bufio.NewScanner(io.LimitReader(r, 64<<10))

	last := "owner exited before guest readiness, inspect sbxr logs"
	for scanner.Scan() {
		last = scanner.Text()
		switch last {
		case "ready":
			return nil
		case "repair":
			return errRepair
		}
	}

	return fmt.Errorf("boot failed: %s", last)
}

func (m manager) boot(name string, ready io.Writer, options daemon.Options) error {
	// A user manager started before the user joined the kvm group may lack access.
	if linuxHost {
		if d := hypervisorCheck(context.Background()); d.Error != "" {
			return fmt.Errorf("%s. %s", d.Error, d.Fix)
		}
	}

	lock, err := m.store.Lock(name)
	if err != nil {
		return fmt.Errorf("reserve VM: %w", err)
	}
	defer func() { _ = lock.Close() }()

	meta, settings, err := m.store.Load(name)
	if err != nil {
		return fmt.Errorf("load VM: %w", err)
	}

	mem, err := config.ParseSize(settings.Mem)
	if err != nil {
		return fmt.Errorf("memory: %w", err)
	}

	files, err := bundled()
	if err != nil {
		return err
	}

	if err := files.check(); err != nil {
		return err
	}

	path := endpoint(m.dir, name)

	control, err := listen(path)
	if err != nil {
		return err
	}

	defer func() { _ = control.Close() }()

	guest, err := listen(path + ".guest")
	if err != nil {
		return err
	}
	defer func() { _ = guest.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	grants, err := credential.New(m.store, name, options.Env)
	if err != nil {
		return fmt.Errorf("check approved providers: %w", err)
	}

	nic, ca, err := connectNetwork(ctx, settings, grants)
	if err != nil {
		return err
	}
	defer func() { _ = nic.Close() }()

	dir := m.store.Dir(name)

	logFile, err := os.OpenFile(filepath.Join(dir, "owner.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("prepare owner diagnostics: %w", err)
	}

	defer func() { _ = logFile.Close() }()

	slog.SetDefault(debug.Logger(logFile).With("vm", name))

	opts := vm.Options{
		Network: nic, Diagnostics: logFile, SSHSocket: "",
		Library: files.library, Kernel: files.kernel, Initramfs: files.initramfs,
		Disk: filepath.Join(dir, "disk.raw"), Console: filepath.Join(dir, "console.log"),
		Socket: path + ".guest", Token: rand.Text(), CPU: settings.CPU, MemoryMiB: int(mem >> 20),
	}

	if err := os.Remove(opts.Console); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reset console: %w", err)
	}

	var launch proto.Request

	launch.CA = ca
	launch.Op = proto.OpLaunch

	launch.Args = slices.Concat(meta.Entrypoint, meta.Cmd)
	launch.Hostname, launch.Env = name, meta.Env
	launch.StopSignal, launch.User, launch.WorkingDir = meta.StopSignal, meta.User, meta.WorkingDir

	if options.Agent != "" {
		opts.SSHSocket = path + ".ssh"

		listener, err := listen(opts.SSHSocket)
		if err != nil {
			return err
		}

		defer func() { _ = listener.Close() }()

		if err := relay.SSH(ctx, listener, opts.Token, options.Agent); err != nil {
			return fmt.Errorf("prepare SSH forwarding: %w", err)
		}

		launch.SSH = true
	}

	if linuxHost {
		stop := watchOwnerShutdown(ctx, path)
		defer stop()
	}

	go daemon.Maintain(ctx, m.dir)

	var dockerPath string
	if settings.Docker {
		dockerPath = DockerPath(m.store.State, name)
	}

	go func() {
		// Boot failure cancels ctx before closing the listeners. Preserve the boot error.
		if err := serve(ctx, control, guest, opts.Token, ready, launch, dockerPath); err != nil && ctx.Err() == nil {
			_, _ = fmt.Fprintln(ready, err)

			os.Exit(1)
		}
	}()

	if err := vm.Boot(opts); err != nil {
		return fmt.Errorf("boot %s: %w", name, err)
	}

	return nil
}
