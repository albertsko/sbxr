package vmstore

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/vm"
)

// ImportResult describes a published import and its removed credential rules.
type ImportResult struct {
	DroppedHosts []string
	Published    bool
}

// Import verifies and publishes a stopped VM archive.
//
//nolint:wrapcheck // The deferred boundary adds operation context after cleanup.
func (s Store) Import(ctx context.Context, filename, name string) (result ImportResult, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("import VM: %w", err)
		}
	}()

	if err := paths.ValidateVMName(name); err != nil {
		return ImportResult{}, err
	}

	for _, socket := range []string{"ctl.sock", "docker.sock"} {
		if err := paths.CheckSocketPath(filepath.Join(s.Run, "vms", name, socket)); err != nil {
			return ImportResult{}, fmt.Errorf("VM runtime path: %w", err)
		}
	}

	lock, err := s.Lock(name)
	if err != nil {
		return ImportResult{}, err
	}

	defer func() { _ = lock.Close() }()

	if err := ctx.Err(); err != nil {
		return ImportResult{}, err
	}

	target, err := s.prepareUnusedTarget(name)
	if err != nil {
		return ImportResult{}, err
	}

	root := filepath.Dir(target)

	input, err := openImportFile(filename)
	if err != nil {
		return ImportResult{}, err
	}

	defer func() { _ = input.Close() }()

	stage, err := os.MkdirTemp(root, "."+name+".stage-*")
	if err != nil {
		return ImportResult{}, fmt.Errorf("create import stage: %w", err)
	}

	defer func() {
		if result.Published {
			return
		}

		if cleanupErr := os.RemoveAll(stage); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove import stage %s: %w", stage, cleanupErr))
		}
	}()
	//nolint:gosec // Import stages are private directories and require owner traversal.
	if err := os.Chmod(stage, 0o700); err != nil {
		return ImportResult{}, fmt.Errorf("set import stage mode: %w", err)
	}

	disk, err := os.OpenFile(filepath.Join(stage, archiveDiskName), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return ImportResult{}, fmt.Errorf("create import disk: %w", err)
	}

	defer func() { _ = disk.Close() }()

	if err := disk.Chmod(0o600); err != nil {
		return ImportResult{}, fmt.Errorf("set import disk mode: %w", err)
	}

	contents, err := readImportArchive(ctx, input, disk)
	if err != nil {
		return ImportResult{}, importStreamError(err)
	}

	config, err := verifyImport(contents)
	if err != nil {
		return ImportResult{}, &archiveVerificationError{message: "verify archive contents failed", cause: err}
	}

	hosts := make([]string, 0, len(config.Credentials))
	for _, rule := range config.Credentials {
		hosts = append(hosts, rule.Host)
	}

	slices.Sort(hosts)
	hosts = slices.Compact(hosts)

	config.Autostart = false
	config.Credentials = []vm.Credential{}

	if err := config.Validate(runtime.GOARCH); err != nil {
		return ImportResult{}, fmt.Errorf("validate sanitized import config: %w", err)
	}

	data, err := json.Marshal(config)
	if err != nil {
		return ImportResult{}, fmt.Errorf("encode import config: %w", err)
	}

	if err := state.AtomicWrite(filepath.Join(stage, archiveConfigName), append(data, '\n')); err != nil {
		return ImportResult{}, fmt.Errorf("write sanitized import config: %w", err)
	}

	if err := disk.Sync(); err != nil {
		return ImportResult{}, fmt.Errorf("sync import disk: %w", err)
	}

	if err := disk.Close(); err != nil {
		return ImportResult{}, fmt.Errorf("close import disk: %w", err)
	}

	if err := s.syncDir(stage); err != nil {
		return ImportResult{}, err
	}

	if err := ctx.Err(); err != nil {
		return ImportResult{}, fmt.Errorf("publish import: %w", err)
	}

	if err := state.RenameNoReplace(stage, target); err != nil {
		return ImportResult{}, fmt.Errorf("publish import: %w", err)
	}

	result = ImportResult{DroppedHosts: hosts, Published: true}
	if err := s.syncDir(root); err != nil {
		return result, fmt.Errorf(
			"complete imported VM is visible but durability is uncertain: %w: %w",
			state.ErrDurability,
			err,
		)
	}

	return result, nil
}

func openImportFile(filename string) (*os.File, error) {
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open import source: %w", err)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("inspect import source: %w", err)
	}

	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("import source must be a regular file")
	}

	return file, nil
}

func verifyImport(contents archiveContents) (vm.Config, error) {
	manifest, err := decodeManifest(contents.manifestData, runtime.GOARCH)
	if err != nil {
		return vm.Config{}, err
	}

	config, err := decodeArchiveConfig(contents.configData, runtime.GOARCH)
	if err != nil {
		return vm.Config{}, err
	}

	if manifest.Config.Size != int64(len(contents.configData)) || manifest.Disk.Size != contents.diskSize ||
		contents.diskSize != config.DiskGiB<<30 {
		return vm.Config{}, errors.New("archive member sizes do not match manifest and VM config")
	}

	if manifest.Config.SHA256 != fmt.Sprintf("sha256:%x", sha256.Sum256(contents.configData)) ||
		manifest.Disk.SHA256 != contents.diskDigest {
		return vm.Config{}, errors.New("archive member digest does not match manifest")
	}

	return config, nil
}

// archiveVerificationError keeps archive-controlled bytes out of public diagnostics while preserving error identity.
type archiveVerificationError struct {
	message string
	cause   error
}

func (e *archiveVerificationError) Error() string { return e.message }
func (e *archiveVerificationError) Unwrap() error { return e.cause }

func importStreamError(err error) error {
	if destination, ok := errors.AsType[*sparseDestinationError](err); ok {
		return destination
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	return &archiveVerificationError{message: "read archive stream failed", cause: err}
}
