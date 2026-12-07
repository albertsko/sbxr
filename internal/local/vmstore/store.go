// Package vmstore publishes VM definitions and serializes persistent disk operations.
package vmstore

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

// Store holds the resolved per-user roots.
type Store struct {
	State, Cache, Run string
	//exhaustruct:optional
	afterSync func(string)
}

// Create installs and publishes a VM while holding its disk lock.
func (s Store) Create(name string, config vm.Config, install func(stage string, lock *os.File) error) error {
	if err := config.Validate(runtime.GOARCH); err != nil {
		return fmt.Errorf("validate VM config: %w", err)
	}

	if err := s.validateTarget(name); err != nil {
		return err
	}

	lock, err := s.Lock(name)
	if err != nil {
		return err
	}

	defer func() { _ = lock.Close() }()

	target, err := s.prepareUnusedTarget(name)
	if err != nil {
		return err
	}

	root := filepath.Dir(target)

	stage, err := os.MkdirTemp(root, "."+name+".stage-*")
	if err != nil {
		return fmt.Errorf("create VM stage: %w", err)
	}

	defer func() { _ = os.RemoveAll(stage) }()

	disk, err := os.OpenFile(filepath.Join(stage, "disk.raw"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("create VM disk: %w", err)
	}

	defer func() { _ = disk.Close() }()

	if err := disk.Truncate(config.DiskGiB << 30); err != nil {
		return fmt.Errorf("size VM disk: %w", err)
	}

	if err := install(stage, lock); err != nil {
		return fmt.Errorf("install VM: %w", err)
	}

	data, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode VM config: %w", err)
	}

	if err := state.AtomicWrite(filepath.Join(stage, "vm.json"), append(data, '\n')); err != nil {
		return fmt.Errorf("write VM config: %w", err)
	}

	if err := disk.Sync(); err != nil {
		return fmt.Errorf("sync VM disk: %w", err)
	}

	if err := disk.Close(); err != nil {
		return fmt.Errorf("close VM disk: %w", err)
	}

	if err := s.syncDir(stage); err != nil {
		return fmt.Errorf("sync VM stage: %w", err)
	}

	if err := os.Rename(stage, target); err != nil {
		return fmt.Errorf("publish VM: %w", err)
	}

	if err := s.syncDir(root); err != nil {
		return fmt.Errorf("sync VM root: %w", err)
	}

	return nil
}

// Names lists published VM names in sorted order.
func (s Store) Names() ([]string, error) {
	if err := s.checkRoot(); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(filepath.Join(s.State, "vms"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list VMs: %w", err)
	}

	var names []string

	for _, entry := range entries {
		if entry.IsDir() && paths.ValidateVMName(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}

	return names, nil
}

// ErrNotFound means the named VM directory does not exist.
var ErrNotFound = errors.New("VM does not exist")

// ErrBusy means another operation owns the VM's persistent disk.
var ErrBusy = errors.New("VM is busy")

// Lock retries contention for up to 250 ms. Close the returned file to release the disk lock.
func (s Store) Lock(name string) (*os.File, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return nil, fmt.Errorf("lock VM: %w", err)
	}

	if err := s.ensureStateRoot(); err != nil {
		return nil, fmt.Errorf("ensure VM state root: %w", err)
	}

	root := filepath.Join(s.State, "locks")
	if err := paths.EnsureRuntime(root); err != nil {
		return nil, fmt.Errorf("create lock root: %w", err)
	}

	file, err := os.OpenFile(filepath.Join(root, name+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open VM lock: %w", err)
	}

	if err := checkFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}

	deadline := time.Now().Add(250 * time.Millisecond)

	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(deadline) {
			break
		}

		time.Sleep(min(10*time.Millisecond, time.Until(deadline))) // Let fork-to-exec descriptor copies close.
	}

	if err != nil {
		_ = file.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrBusy, name)
		}

		return nil, fmt.Errorf("lock VM: %w", err)
	}

	return file, nil
}

// Remove removes a VM while holding its disk lock.
func (s Store) Remove(name string) error {
	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	if err := s.checkRoot(); err != nil {
		return err
	}

	if err := s.cleanAbandoned(filepath.Join(s.State, "vms"), name); err != nil {
		return err
	}

	if err := checkDirectory(filepath.Join(s.State, "vms", name)); err != nil {
		return err
	}

	root := filepath.Join(s.State, "vms")

	hidden := filepath.Join(root, "."+name+".removing")
	if err := os.Rename(filepath.Join(root, name), hidden); err != nil {
		return fmt.Errorf("unpublish VM: %w", err)
	}

	if err := s.syncDir(root); err != nil {
		return fmt.Errorf("sync unpublished VM: %w", err)
	}

	if err := os.RemoveAll(hidden); err != nil {
		return fmt.Errorf("clean removed VM: %w", err)
	}

	if err := s.syncDir(filepath.Join(s.State, "vms")); err != nil {
		return fmt.Errorf("sync removed VM directory: %w", err)
	}

	return nil
}

// Read reads a strict VM definition.
func (s Store) Read(name string) (vm.Config, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return vm.Config{}, fmt.Errorf("read VM: %w", err)
	}

	if err := s.checkRoot(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return vm.Config{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		}

		return vm.Config{}, err
	}

	if err := checkDirectory(filepath.Join(s.State, "vms", name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return vm.Config{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		}

		return vm.Config{}, err
	}

	file, err := openManagedFile(filepath.Join(s.State, "vms", name, "vm.json"))
	if err != nil {
		return vm.Config{}, err
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(file)
	if err != nil {
		return vm.Config{}, fmt.Errorf("read VM config: %w", err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config, json.RejectUnknownMembers(true)); err != nil {
		return vm.Config{}, fmt.Errorf("decode VM config: %w", err)
	}

	if err := config.Validate(runtime.GOARCH); err != nil {
		return vm.Config{}, fmt.Errorf("validate VM config: %w", err)
	}

	return config, nil
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect VM directory: %w", err)
	}

	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return fmt.Errorf("VM directory %s must be a real directory with mode 0700", path)
	}

	return nil
}

func (s Store) cleanAbandoned(root, name string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("list VM stages: %w", err)
	}

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "."+name+".stage-") && entry.Name() != "."+name+".removing" {
			continue
		}

		// Persist an earlier unpublish before deleting any leftover VM contents.
		if err := s.syncDir(root); err != nil {
			return fmt.Errorf("sync cleanup parent: %w", err)
		}

		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return fmt.Errorf("remove abandoned VM directory: %w", err)
		}

		if err := s.syncDir(root); err != nil {
			return fmt.Errorf("sync cleaned VM directory: %w", err)
		}
	}

	return nil
}

func checkFile(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect VM file: %w", err)
	}

	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("VM file %s must be regular with mode 0600", file.Name())
	}

	return nil
}

func (s Store) checkRoot() error {
	if err := checkDirectory(s.State); err != nil {
		return err
	}

	return checkDirectory(filepath.Join(s.State, "vms"))
}

func (s Store) syncDir(path string) error {
	if err := state.SyncDirectory(path); err != nil {
		return fmt.Errorf("sync directory %s: %w", path, err)
	}

	if s.afterSync != nil {
		s.afterSync(path)
	}

	return nil
}

func (s Store) ensureStateRoot() error {
	missing, err := missingDirs(s.State)
	if err != nil {
		return err
	}

	if err := paths.EnsureRuntime(s.State); err != nil {
		return fmt.Errorf("create state hierarchy: %w", err)
	}

	// Persist only the entries this call created. Untouched ancestors may be search-only or
	// reject directory sync. Accepted risk: a crash between mkdir and sync on an earlier call
	// leaves those entries unsynced; the next create syncs everything below the state root.
	for _, dir := range missing {
		if err := s.syncDir(filepath.Dir(dir)); err != nil {
			return fmt.Errorf("sync parent of new state directory %s: %w", dir, err)
		}
	}

	return nil
}

// missingDirs lists path and its absent ancestors, deepest first.
func missingDirs(path string) ([]string, error) {
	var missing []string

	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		_, err := os.Lstat(dir)
		if err == nil {
			return missing, nil
		}

		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect state directory %s: %w", dir, err)
		}

		missing = append(missing, dir)

		if filepath.Dir(dir) == dir {
			return missing, nil
		}
	}
}

// ConsolePath returns the VM's console log path.
func (s Store) ConsolePath(name string) string {
	return filepath.Join(s.State, "vms", name, "console.log")
}

// DockerSocketPath returns the runtime path of the VM's Docker socket.
func (s Store) DockerSocketPath(name string) string {
	return filepath.Join(s.Run, "vms", name, "docker.sock")
}

// SavePorts persists the validated config. The caller must hold the VM lock.
func (s Store) SavePorts(name string, config vm.Config) error {
	return s.saveConfig(name, config, state.AtomicWrite)
}

func (s Store) saveConfig(name string, config vm.Config, write func(string, []byte) error) error {
	if err := paths.ValidateVMName(name); err != nil {
		return fmt.Errorf("save VM config: %w", err)
	}

	if err := config.Validate(runtime.GOARCH); err != nil {
		return fmt.Errorf("validate VM config: %w", err)
	}

	if err := s.checkRoot(); err != nil {
		return err
	}

	dir := filepath.Join(s.State, "vms", name)
	if err := checkDirectory(dir); err != nil {
		return err
	}

	data, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode VM config: %w", err)
	}

	data = append(data, '\n')

	path := filepath.Join(dir, "vm.json")
	if err := write(path, data); err != nil {
		if errors.Is(err, state.ErrDurability) {
			return fmt.Errorf("save VM config (requested config is visible, durability uncertain): %w", err)
		}

		return fmt.Errorf("save VM config: %w", err)
	}

	return nil
}

func openManagedFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open managed VM file: %w", err)
	}

	if err := checkFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}

	return file, nil
}

// prepareUnusedTarget requires the caller to hold the VM lock.
func (s Store) prepareUnusedTarget(name string) (string, error) {
	root := filepath.Join(s.State, "vms")

	if err := paths.EnsureRuntime(root); err != nil {
		return "", fmt.Errorf("create VM root: %w", err)
	}

	if err := s.syncDir(s.State); err != nil {
		return "", fmt.Errorf("sync VM state root: %w", err)
	}

	if err := s.cleanAbandoned(root, name); err != nil {
		return "", err
	}

	if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
		return "", fmt.Errorf("VM %q: %w", name, os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect VM: %w", err)
	}

	return filepath.Join(root, name), nil
}

func (s Store) validateTarget(name string) error {
	if err := paths.ValidateVMName(name); err != nil {
		return fmt.Errorf("validate VM name: %w", err)
	}

	for _, socket := range []string{"ctl.sock", "docker.sock"} {
		if err := paths.CheckSocketPath(filepath.Join(s.Run, "vms", name, socket)); err != nil {
			return fmt.Errorf("VM runtime path: %w", err)
		}
	}

	return nil
}
