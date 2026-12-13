// Package backup transfers stopped VMs without host credentials or runtime state.
package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/host/config"
)

// Version 1 stores a length-prefixed JSON header and sparse blocks in zstd,
// followed by the SHA-256 of the compressed stream. Integers are little-endian int64.
const maxHeader = 16 << 20

type header struct {
	Version  int             `json:"sbxr_backup"`
	Metadata config.Metadata `json:"metadata"`
	Settings config.Settings `json:"settings"`
	Dropped  []string        `json:"dropped"`
}

func (h header) capacity() (int64, error) {
	if h.Version != 1 {
		return 0, fmt.Errorf("unsupported sbxr backup version %d", h.Version)
	}

	if h.Metadata.Arch != runtime.GOARCH {
		return 0, fmt.Errorf("backup architecture %q does not match %s", h.Metadata.Arch, runtime.GOARCH)
	}

	size, err := config.ParseSize(h.Metadata.Disk)
	if err != nil || size > 1<<50 {
		return 0, fmt.Errorf("invalid backup disk size %q", h.Metadata.Disk)
	}

	return size, nil
}

func Export(ctx context.Context, store config.Store, name, path string) error {
	lock, err := store.LockForExport(name)
	if err != nil {
		return fmt.Errorf("reserve VM for export: %w", err)
	}
	defer func() { _ = lock.Close() }()

	meta, settings, err := store.Load(name)
	if err != nil {
		return fmt.Errorf("load VM for export: %w", err)
	}

	var dropped []string
	for _, credential := range settings.Credentials {
		dropped = append(dropped, credential.Host)
	}

	settings.Credentials = nil
	settings.Autostart = false
	h := header{Version: 1, Metadata: meta, Settings: settings, Dropped: dropped}

	disk, err := os.Open(filepath.Join(store.Dir(name), "disk.raw"))
	if err != nil {
		return fmt.Errorf("open VM disk: %w", err)
	}
	defer func() { _ = disk.Close() }()

	if err := unix.Flock(int(disk.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("reserve VM disk for export (busy): %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".backup-*")
	if err != nil {
		return fmt.Errorf("stage backup: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()

	if err := errors.Join(encode(ctx, tmp, disk, h), tmp.Close()); err != nil {
		return fmt.Errorf("export VM %q: %w", name, err)
	}

	if err := os.Link(tmp.Name(), path); err != nil {
		return fmt.Errorf("publish backup: %w", err)
	}

	return nil
}

func encode(ctx context.Context, dst io.Writer, disk *os.File, h header) error {
	size, err := h.capacity()
	if err != nil {
		return err
	}

	info, err := disk.Stat()
	if err != nil {
		return fmt.Errorf("inspect disk: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() != size {
		return errors.New("VM disk does not match installed capacity")
	}

	raw, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("encode backup metadata: %w", err)
	}

	if len(raw) > maxHeader {
		return errors.New("backup metadata too large")
	}

	sum := sha256.New()

	w, err := zstd.NewWriter(io.MultiWriter(dst, sum), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return fmt.Errorf("initialize compression: %w", err)
	}

	if err := errors.Join(writeStream(ctx, w, raw, disk, size), w.Close()); err != nil {
		return fmt.Errorf("compress backup: %w", err)
	}

	if _, err := dst.Write(sum.Sum(nil)); err != nil {
		return fmt.Errorf("write checksum: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("finish backup: %w", err)
	}

	return nil
}

func Import(ctx context.Context, store config.Store, path, name string) ([]string, error) {
	if err := config.ValidateName(name); err != nil {
		return nil, fmt.Errorf("invalid import name: %w", err)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open backup: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect backup: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() <= sha256.Size {
		return nil, errors.New("expected a complete sbxr backup file")
	}

	sum := sha256.New()
	payload := io.LimitReader(f, info.Size()-sha256.Size)

	r, err := zstd.NewReader(io.TeeReader(payload, sum), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20))
	if err != nil {
		return nil, fmt.Errorf("initialize decompression: %w", err)
	}
	defer r.Close()

	h, err := readHeader(r)
	if err != nil {
		return nil, fmt.Errorf("read backup metadata: %w", err)
	}

	size, err := h.capacity()
	if err != nil {
		return nil, err
	}

	h.Metadata.Name = name

	h.Settings.Autostart = false
	for _, credential := range h.Settings.Credentials {
		h.Dropped = append(h.Dropped, credential.Host)
	}

	h.Settings.Credentials = nil

	// Validate untrusted host names before returning them for display.
	check := config.Defaults(false)

	check.AllowedDomains = h.Dropped
	if err := check.Validate(); err != nil {
		return nil, fmt.Errorf("invalid dropped credential hosts: %w", err)
	}

	err = store.Create(h.Metadata, h.Settings, func(dir string) error {
		disk, err := os.OpenFile(filepath.Join(dir, "disk.raw"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("create disk: %w", err)
		}

		if err := errors.Join(readBlocks(ctx, r, disk, size), disk.Close()); err != nil {
			return fmt.Errorf("restore disk: %w", err)
		}

		var want [sha256.Size]byte
		if _, err := io.ReadFull(f, want[:]); err != nil {
			return fmt.Errorf("read checksum: %w", err)
		}

		if !bytes.Equal(want[:], sum.Sum(nil)) {
			return errors.New("backup checksum mismatch")
		}

		return ctx.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("import VM %q: %w", name, err)
	}

	return h.Dropped, nil
}

func readHeader(r io.Reader) (header, error) {
	var n int64
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return header{}, fmt.Errorf("read header length: %w", err)
	}

	if n <= 0 || n > maxHeader {
		return header{}, errors.New("invalid backup header length")
	}

	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return header{}, fmt.Errorf("read header: %w", err)
	}

	var h header
	if err := json.Unmarshal(raw, &h); err != nil {
		return header{}, fmt.Errorf("decode header: %w", err)
	}

	return h, nil
}
