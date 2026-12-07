// Package vmrun runs the isolated VM child while retaining exclusive disk ownership.
package vmrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

var layerDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Install fills only the staged disk supplied by Store.Create.
func Install(
	ctx context.Context,
	store vmstore.Store,
	stage string,
	lock *os.File,
	cfg vm.Config,
	layers []proto.Layer,
) error {
	if err := cfg.Validate(runtime.GOARCH); err != nil {
		return fmt.Errorf("validate install config: %w", err)
	}

	if err := paths.EnsureRuntime(store.Run); err != nil {
		return fmt.Errorf("prepare install runtime: %w", err)
	}

	run, err := os.MkdirTemp(store.Run, "i-")
	if err != nil {
		return fmt.Errorf("create install runtime: %w", err)
	}

	defer func() { _ = os.RemoveAll(run) }()

	socket := filepath.Join(run, "install.sock")
	if err := paths.CheckSocketPath(socket); err != nil {
		return fmt.Errorf("install bridge: %w", err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("listen for installer: %w", err)
	}

	defer func() { _ = listener.Close() }()

	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}

	payload := filepath.Join(filepath.Dir(executable), "libexec", "sbxr")
	boot := vmm.Config{
		LibDir: payload, Kernel: filepath.Join(payload, "kernel"), Initramfs: filepath.Join(payload, "initramfs.cpio"),

		Cmdline:   "sbxr.mode=install",
		CPUs:      uint8(cfg.CPUs),       // #nosec G115 -- Config.Validate bounds CPUs.
		MemoryMiB: uint32(cfg.MemoryMiB), // #nosec G115 -- Config.Validate bounds memory.

		Disks: []vmm.Disk{{ID: vmm.RootBlockID, Path: filepath.Join(stage, "disk.raw"), ReadOnly: false}},
		NetFD: -1, MAC: "", VsockPorts: []vmm.VsockPort{{Port: 1026, Path: socket, Listen: false}},
		ConsolePath: filepath.Join(run, "console.log"),
	}

	child, release, err := launchChild(ctx, executable, "install", lock, boot)
	if err != nil {
		return err
	}
	defer release()
	// Closing the listener when the child exits also wakes an install that never connected.

	transfer := make(chan error, 1)

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			transfer <- fmt.Errorf("accept installer: %w", err)
			return
		}
		defer func() { _ = conn.Close() }()

		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()

		transfer <- sendLayers(conn, store.Cache, layers)
	}()

	if err := completeInstall(ctx, child, transfer, listener.Close); err != nil {
		console, _ := os.ReadFile(boot.ConsolePath)
		return fmt.Errorf("installer failed: %w\n%s", err, console)
	}

	return nil
}

func sendLayers(conn io.ReadWriteCloser, cache string, layers []proto.Layer) error {
	acknowledged := make(chan error, 1)

	go func() {
		err := proto.ReadInstallResult(conn)
		if err != nil {
			_ = conn.Close()
		}

		acknowledged <- err
	}()

	sendErr := writeLayers(conn, cache, layers)
	if sendErr != nil {
		var transport *net.OpError
		// A peer disconnect may leave its failure record buffered. Let the reader consume it.
		if !errors.As(sendErr, &transport) && !errors.Is(sendErr, io.ErrClosedPipe) {
			_ = conn.Close()
		}
	}

	return errors.Join(sendErr, <-acknowledged)
}

func writeLayers(conn io.Writer, cache string, layers []proto.Layer) error {
	if err := guestapi.WriteFrame(conn, len(layers)); err != nil {
		return fmt.Errorf("send layer count: %w", err)
	}

	for _, layer := range layers {
		if err := sendLayer(conn, cache, layer); err != nil {
			return err
		}
	}

	return nil
}

func sendLayer(dst io.Writer, cache string, layer proto.Layer) error {
	if !layerDigest.MatchString(layer.Digest) || layer.Size < 0 {
		return errors.New("invalid cached layer descriptor")
	}

	file, err := os.Open(filepath.Join(cache, "blobs", "sha256", strings.TrimPrefix(layer.Digest, "sha256:")))
	if err != nil {
		return fmt.Errorf("open install layer: %w", err)
	}

	defer func() { _ = file.Close() }()

	if err := guestapi.WriteFrame(dst, layer); err != nil {
		return fmt.Errorf("send layer descriptor: %w", err)
	}

	if _, err := io.CopyN(dst, file, layer.Size); err != nil {
		return fmt.Errorf("send layer payload: %w", err)
	}

	return nil
}

func completeInstall(ctx context.Context, child *exec.Cmd, transfer <-chan error, closeListener func() error) error {
	exited := make(chan error, 1)

	go func() {
		err := child.Wait()

		if closeListener != nil {
			_ = closeListener()
		}

		exited <- err
	}()

	stop := context.AfterFunc(ctx, func() { _ = child.Process.Kill() })
	defer stop()

	err := <-transfer
	if err != nil {
		_ = child.Process.Kill()
	}

	return errors.Join(err, <-exited, ctx.Err())
}
