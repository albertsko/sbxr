package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/vmrun"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
)

// List discovers persistent VMs and runtime-only hosts without a daemon.
func List(ctx context.Context, store vmstore.Store) ([]Entry, error) {
	names, err := store.Names()
	if err != nil {
		return nil, fmt.Errorf("list VM state: %w", err)
	}

	runtime, err := os.ReadDir(filepath.Join(store.Run, "vms"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("list VM runtime: %w", err)
	}

	for _, dir := range runtime {
		if !dir.IsDir() || paths.ValidateVMName(dir.Name()) != nil {
			continue
		}

		_, err := os.Lstat(filepath.Join(store.Run, "vms", dir.Name(), "ctl.sock"))
		if !errors.Is(err, os.ErrNotExist) {
			names = append(names, dir.Name())
		}
	}

	slices.Sort(names)
	names = slices.Compact(names)
	entries := make([]Entry, len(names))
	jobs := make(chan int)

	var workers sync.WaitGroup
	for range min(8, len(names)) {
		workers.Go(func() {
			for index := range jobs {
				entries[index] = inspect(ctx, store, names[index])
			}
		})
	}

	for index := range names {
		jobs <- index
	}

	close(jobs)
	workers.Wait()

	return entries, nil
}

func inspect(ctx context.Context, store vmstore.Store, name string) Entry {
	entry := Entry{
		Name:      name,
		Status:    proto.Status{},
		Autostart: false,
		Image:     "",
		Ports:     []string{},
		Version:   "",
		Error:     "",
		DNS:       nil,
	}

	var diagnostics []string

	config, err := store.Read(name)
	if err != nil {
		diagnostics = append(diagnostics, err.Error())
	} else {
		entry.Autostart = config.Autostart

		entry.Image = config.Image.Ref
		for _, port := range config.Ports {
			entry.Ports = append(entry.Ports, port.String())
		}
	}

	status, version, err := vmrun.Inspect(ctx, store, name)
	entry.Status, entry.DNS, entry.Version = status.Status, status.DNS, version

	if err != nil {
		entry.State = "unknown"

		diagnostics = append(diagnostics, err.Error())
	}

	entry.Reason = boundDiagnostic(entry.Reason, 1024)
	if entry.DNS != nil {
		entry.DNS.DiscoveryError = boundDiagnostic(entry.DNS.DiscoveryError, 1024)
	}

	entry.Error = boundDiagnostic(strings.Join(diagnostics, "; "), 4096)

	return entry
}

func boundDiagnostic(value string, limit int) string {
	if len(value) <= limit {
		return value
	}

	const marker = "... [truncated]"

	return strings.ToValidUTF8(value[:limit-len(marker)], "") + marker
}
