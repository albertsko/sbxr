package vmstore

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

// Export writes a stopped VM to an archive without replacing an existing destination.
//
//nolint:wrapcheck // The deferred boundary adds operation context after cleanup.
func (s Store) Export(ctx context.Context, name, filename string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("export VM: %w", resultErr)
		}
	}()

	parentPath, basename := filepath.Split(filename)
	if basename == "" {
		return errors.New("export destination must have a filename")
	}

	if parentPath == "" {
		parentPath = "./"
	}

	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := s.checkRoot(); err != nil {
		return err
	}

	dir := filepath.Join(s.State, "vms", name)
	if err := checkDirectory(dir); err != nil {
		return err
	}

	configFile, err := openManagedFile(filepath.Join(dir, archiveConfigName))
	if err != nil {
		return err
	}
	defer func() { _ = configFile.Close() }()

	data, err := io.ReadAll(io.LimitReader(configFile, archiveConfigLimit+1))
	if err != nil {
		return fmt.Errorf("read export config: %w", err)
	}

	config, err := decodeArchiveConfig(data, runtime.GOARCH)
	if err != nil {
		return err
	}

	disk, err := openManagedFile(filepath.Join(dir, archiveDiskName))
	if err != nil {
		return err
	}
	defer func() { _ = disk.Close() }()

	info, err := disk.Stat()
	if err != nil {
		return fmt.Errorf("inspect export disk: %w", err)
	}

	if info.Size() != config.DiskGiB<<30 {
		return errors.New("export disk size does not match VM config")
	}

	parent, err := os.OpenFile(parentPath, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("open export destination directory: %w", err)
	}
	defer func() { _ = parent.Close() }()

	var targetInfo unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), basename, &targetInfo, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return fmt.Errorf("export destination: %w", os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect export destination: %w", err)
	}

	tempName := ".sbxr-export-" + rand.Text()

	fd, err := unix.Openat(int(parent.Fd()), tempName, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("create export temporary file: %w", err)
	}

	tempPath := parentPath + tempName
	temp := os.NewFile(uintptr(fd), tempPath)
	published := false

	defer func() {
		_ = temp.Close()

		if !published {
			if err := unix.Unlinkat(int(parent.Fd()), tempName, 0); err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("remove export temporary file %s: %w", tempPath, err))
			}
		}
	}()

	if err := temp.Chmod(0o600); err != nil {
		return fmt.Errorf("set export archive mode: %w", err)
	}

	if err := writeExport(ctx, temp, data, config, disk); err != nil {
		return err
	}

	if err := temp.Sync(); err != nil {
		return fmt.Errorf("sync export archive: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close export archive: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("publish export: %w", err)
	}

	if err := state.RenameNoReplaceAt(int(parent.Fd()), tempName, int(parent.Fd()), basename); err != nil {
		return fmt.Errorf("publish export: %w", err)
	}

	published = true

	if err := parent.Sync(); err != nil {
		return fmt.Errorf("complete archive is visible but durability is uncertain: %w: %w", state.ErrDurability, err)
	}

	return nil
}

func writeExport(ctx context.Context, output io.Writer, data []byte, config vm.Config, disk *os.File) error {
	encoder, err := zstd.NewWriter(output, zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithWindowSize(8<<20))
	if err != nil {
		return fmt.Errorf("create export compressor: %w", err)
	}
	defer func() { _ = encoder.Close() }()

	writer := tar.NewWriter(encoder)
	if err := writeExportMember(writer, archiveConfigName, data); err != nil {
		return err
	}

	diskSize := config.DiskGiB << 30
	if err := writeExportHeader(writer, archiveDiskName, diskSize); err != nil {
		return err
	}

	hash := sha256.New()
	buffer := make([]byte, 1<<20)

	for remaining := diskSize; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("copy export disk: %w", err)
		}

		block := buffer[:min(int64(len(buffer)), remaining)]
		if _, err := io.ReadFull(disk, block); err != nil {
			return fmt.Errorf("read export disk: %w", err)
		}

		if _, err := writer.Write(block); err != nil {
			return fmt.Errorf("write export disk: %w", err)
		}

		_, _ = hash.Write(block)
		remaining -= int64(len(block))
	}

	info, err := disk.Stat()
	if err != nil {
		return fmt.Errorf("inspect completed export disk: %w", err)
	}

	if info.Size() != diskSize {
		return errors.New("export disk size changed while copying")
	}

	manifest := archiveManifest{
		Version: archiveVersion, BootABI: vm.BootABI, Arch: config.Arch,
		Config: archiveFile{Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))},
		Disk:   archiveFile{Size: diskSize, SHA256: fmt.Sprintf("sha256:%x", hash.Sum(nil))},
	}

	manifestData, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("encode export manifest: %w", err)
	}

	if err := writeExportMember(writer, archiveManifestName, manifestData); err != nil {
		return err
	}

	if err := writer.Close(); err != nil {
		return fmt.Errorf("close export tar: %w", err)
	}

	if err := encoder.Close(); err != nil {
		return fmt.Errorf("close export compressor: %w", err)
	}

	return nil
}

func writeExportHeader(writer *tar.Writer, name string, size int64) error {
	// GNU headers represent disks above 8 GiB without emitting extension members.
	var header tar.Header

	header.Name, header.Mode, header.Size = name, 0o600, size

	header.Typeflag, header.Format = tar.TypeReg, tar.FormatGNU
	if err := writer.WriteHeader(&header); err != nil {
		return fmt.Errorf("write export header: %w", err)
	}

	return nil
}

func writeExportMember(writer *tar.Writer, name string, data []byte) error {
	if err := writeExportHeader(writer, name, int64(len(data))); err != nil {
		return err
	}

	if _, err := writer.Write(data); err != nil {
		return fmt.Errorf("write export member: %w", err)
	}

	return nil
}
