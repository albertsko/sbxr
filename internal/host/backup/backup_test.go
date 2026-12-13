package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/host/config"
)

const (
	capacity = 32 << 20
	host     = "example.com"
	dev      = "dev"
)

func fixture(t *testing.T) (config.Store, string) {
	t.Helper()

	store := config.Store{Config: t.TempDir(), State: t.TempDir(), Cache: t.TempDir()}
	meta := config.Metadata{Name: dev, Arch: runtime.GOARCH, Disk: "32MiB", Source: "archive:test", Cmd: []string{"echo", "hello"}}
	settings := config.Defaults(false)
	settings.CPU = 3
	settings.Autostart = true
	settings.Credentials = []config.Credential{{Host: host, Command: []string{"/private/provider", "secret"}}}

	err := store.Create(meta, settings, func(dir string) error {
		f, err := os.Create(filepath.Join(dir, "disk.raw"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()

		if _, err := f.WriteAt([]byte("guest"), capacity-5); err != nil {
			t.Fatal(err)
		}

		if _, err := f.WriteAt([]byte("data"), blockSize-2); err != nil {
			t.Fatal(err)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Use(dev); err != nil {
		t.Fatal(err)
	}

	return store, filepath.Join(t.TempDir(), "backup.zst")
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()

	store, path := fixture(t)
	if err := os.WriteFile(store.Path("dev"), []byte("pending edit"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Export(t.Context(), store, "dev", path); err != nil {
		t.Fatal(err)
	}

	dropped, err := Import(t.Context(), store, path, "copy")
	if err != nil || !slices.Equal(dropped, []string{host}) {
		t.Fatalf("dropped %v: %v", dropped, err)
	}

	meta, settings, err := store.Load("copy")
	if err != nil {
		t.Fatal(err)
	}

	if meta.Name != "copy" || !slices.Equal(meta.Cmd, []string{"echo", "hello"}) ||
		settings.CPU != 3 || settings.Autostart || len(settings.Credentials) != 0 {
		t.Fatalf("unexpected restored VM: %+v %+v", meta, settings)
	}

	if current, err := store.Current(); err != nil || current != dev {
		t.Fatalf("selection %q: %v", current, err)
	}

	disk := filepath.Join(store.Dir("copy"), "disk.raw")

	var stat unix.Stat_t
	if err := unix.Stat(disk, &stat); err != nil || stat.Size != capacity || stat.Blocks*512 >= capacity {
		t.Fatalf("expected sparse disk: %+v %v", stat, err)
	}

	for _, name := range []string{dev, "copy"} {
		data, err := os.ReadFile(filepath.Join(store.Dir(name), "disk.raw"))
		if err != nil || !bytes.Equal(data[blockSize-2:blockSize+2], []byte("data")) ||
			!bytes.Equal(data[capacity-5:], []byte("guest")) {
			t.Fatalf("wrong disk contents for %s: %v", name, err)
		}
	}
}

type pausedExport struct {
	context.Context
	pause func()
}

func (c pausedExport) Err() error {
	c.pause()

	return c.Context.Err() //nolint:wrapcheck // Preserve the context cancellation sentinel.
}

func TestExclusiveDestinations(t *testing.T) {
	t.Parallel()

	t.Run("concurrent export", func(t *testing.T) {
		store, path := fixture(t)
		reading, resume := make(chan struct{}), make(chan struct{})
		// Pause at the first cancellation check in the disk stream.
		ctx := pausedExport{t.Context(), sync.OnceFunc(func() {
			close(reading)
			<-resume
		})}
		done := make(chan error, 1)

		go func() { done <- Export(ctx, store, dev, path) }()

		select {
		case <-reading:
		case err := <-done:
			t.Fatalf("export ended before reading disk: %v", err)
		}

		if running, err := store.Running(dev); running || err != nil {
			t.Errorf("expected stopped VM during export: running=%v, err=%v", running, err)
		}

		if busy, err := store.Busy(dev); !busy || err != nil {
			t.Errorf("expected busy VM during export: busy=%v, err=%v", busy, err)
		}

		if lock, err := store.Lock(dev); !errors.Is(err, unix.EWOULDBLOCK) {
			_ = lock.Close()

			t.Errorf("expected blocked start: %v", err)
		}

		if err := Export(t.Context(), store, dev, path+".other"); !errors.Is(err, unix.EWOULDBLOCK) {
			t.Errorf("expected blocked second export: %v", err)
		}

		close(resume)

		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})

	store, path := fixture(t)
	lock, err := store.Lock("dev")
	if err != nil {
		t.Fatal(err)
	}

	if err := Export(t.Context(), store, "dev", path); err == nil {
		t.Fatal("exported busy VM")
	}

	lock.Close()

	if err := Export(t.Context(), store, "dev", path); err != nil {
		t.Fatal(err)
	}

	if err := Export(t.Context(), store, "dev", path); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing backup: %v", err)
	}

	if _, err := Import(t.Context(), store, path, "dev"); err == nil {
		t.Fatal("replaced existing VM")
	}
}

func TestFailedTransfers(t *testing.T) {
	t.Parallel()

	store, path := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if err := Export(ctx, store, "dev", path); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled export: %v", err)
	}

	if err := Export(t.Context(), store, "dev", path); err != nil {
		t.Fatal(err)
	}

	if _, err := Import(ctx, store, path, "copy"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled import: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	data[len(data)-1] ^= 1
	for _, broken := range [][]byte{data, data[:len(data)/2]} {
		if err := os.WriteFile(path, broken, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := Import(t.Context(), store, path, "copy"); err == nil {
			t.Fatal("accepted corrupt backup")
		}

		if names, err := store.List(); err != nil || !slices.Equal(names, []string{dev}) {
			t.Fatalf("installed VMs %v: %v", names, err)
		}

		if _, err := os.Stat(store.Path("copy")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial settings: %v", err)
		}
	}
}

func TestUntrustedBackup(t *testing.T) {
	t.Parallel()

	store, path := fixture(t)

	meta, settings, err := store.Load(dev)
	if err != nil {
		t.Fatal(err)
	}

	h := header{Version: 1, Metadata: meta, Settings: settings}
	foreign := h
	foreign.Metadata.Arch = "unknown"
	future := h
	future.Version++

	for _, invalid := range []struct {
		header header
		offset int64
	}{
		{foreign, capacity},
		{future, capacity},
		{h, -blockSize},
		{h, 1},
		{h, capacity + blockSize},
	} {
		writeBackup(t, path, invalid.header, invalid.offset)

		if _, err := Import(t.Context(), store, path, "copy"); err == nil {
			t.Fatalf("accepted invalid backup: %+v", invalid)
		}
	}

	// A valid checksum cannot authorize imported providers or autostart.
	writeBackup(t, path, h, capacity)

	dropped, err := Import(t.Context(), store, path, "copy")
	if err != nil || !slices.Equal(dropped, []string{host}) {
		t.Fatalf("dropped %v: %v", dropped, err)
	}

	_, restored, err := store.Load("copy")
	if err != nil || restored.Autostart || len(restored.Credentials) != 0 {
		t.Fatalf("unsafe imported settings: %+v %v", restored, err)
	}
}

func writeBackup(t *testing.T, path string, h header, offset int64) {
	t.Helper()

	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}

	payload := binary.LittleEndian.AppendUint64(nil, uint64(len(raw)))
	payload = append(payload, raw...)
	payload = binary.LittleEndian.AppendUint64(payload, uint64(offset))

	w, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	data := w.EncodeAll(payload, nil)
	sum := sha256.Sum256(data)

	if err := os.WriteFile(path, append(data, sum[:]...), 0o600); err != nil {
		t.Fatal(err)
	}
}
