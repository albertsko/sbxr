package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
)

// Disk formats and installs the disk. Only the exact install boot mode may call it.
func Disk() (result error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("create install vsock: %w", err)
	}

	stream := os.NewFile(uintptr(fd), "install vsock")

	if err := unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: 1026, Flags: 0}); err != nil {
		_ = stream.Close()
		return fmt.Errorf("connect install host: %w", err)
	}

	defer func() { result = finishInstall(stream, result) }()

	format := exec.CommandContext(context.Background(), "/mke2fs", "-t", "ext4", "-F", "/dev/vda")

	format.Stdout, format.Stderr = os.Stdout, os.Stderr
	if err := format.Run(); err != nil {
		return fmt.Errorf("format VM disk: %w", err)
	}

	if err := unix.Mount("/dev/vda", "/sysroot", "ext4", 0, ""); err != nil {
		return fmt.Errorf("mount install disk: %w", err)
	}

	if err := receiveLayers("/sysroot", stream); err != nil {
		return err
	}

	disk, err := os.Open("/sysroot")
	if err != nil {
		return fmt.Errorf("open installed filesystem: %w", err)
	}

	syncErr := unix.Syncfs(int(disk.Fd()))
	if err := errors.Join(syncErr, disk.Close()); err != nil {
		return fmt.Errorf("sync installed filesystem: %w", err)
	}

	if err := unix.Unmount("/sysroot", 0); err != nil {
		return fmt.Errorf("unmount installed filesystem: %w", err)
	}

	return nil
}

func receiveLayers(root string, stream io.Reader) error {
	var count int
	if err := guestapi.ReadFrame(stream, &count); err != nil {
		return fmt.Errorf("read layer count: %w", err)
	}

	if count < 0 || count > 65536 {
		return errors.New("invalid install layer count")
	}

	for range count {
		var layer proto.Layer
		if err := guestapi.ReadFrame(stream, &layer); err != nil {
			return fmt.Errorf("read layer descriptor: %w", err)
		}

		if layer.Size < 0 {
			return errors.New("negative layer size")
		}

		payload := &io.LimitedReader{R: stream, N: layer.Size}
		if err := Apply(root, layer, payload); err != nil {
			return fmt.Errorf("apply install layer: %w", err)
		}

		if payload.N != 0 {
			return io.ErrUnexpectedEOF
		}
	}

	return nil
}

func finishInstall(stream io.WriteCloser, result error) error {
	writeErr := proto.WriteInstallResult(stream, result)
	return errors.Join(result, writeErr, stream.Close())
}
