// Package state stores daemon-owned host VM state.
package state

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	vmStateName      = "vm.json"
	dataDiskName     = "data.img"
	consoleName      = "console.log"
	journalName      = "journal.log"
	caDirectoryName  = "ca"
	maxVMStateBytes  = 1 << 20
	maxDataDiskBytes = 1 << 50
)

var (
	ErrNotFound = errors.New("host VM state not found") // ErrNotFound means a host VM has no persisted state.
	// ErrProcessChanged means a persisted process identity no longer names the same process.
	ErrProcessChanged = errors.New("host VM process identity changed")
)

// ProcessKind identifies a supervised host VM process.
type ProcessKind string

const (
	ProcessVM      ProcessKind = "vm"      // ProcessVM is the libkrun worker.
	ProcessNetkeep ProcessKind = "netkeep" // ProcessNetkeep is the network descriptor custodian.
)

// ProcessIdentity identifies one process without trusting its PID alone.
type ProcessIdentity struct {
	Kind        ProcessKind `json:"kind"`
	PID         int         `json:"pid"`
	StartTime   uint64      `json:"start_time"`
	Executable  string      `json:"executable"`
	Generation  uint64      `json:"generation"`
	BootSession string      `json:"boot_session"`
}

// IntentKind distinguishes conditional lifecycle recovery from manual stop.
type IntentKind string

const (
	IntentIdleStop IntentKind = "idle_stop"
	IntentWake     IntentKind = "wake"
)

// VM is the durable lifecycle state for one host VM.
type VM struct {
	//exhaustruct:optional
	AgentProtocol uint16 `json:"agent_protocol"`
	//exhaustruct:optional
	RestartRequired       bool              `json:"restart_required,omitempty"`
	HostID                string            `json:"host_id,omitempty"`
	CAProvisionPending    bool              `json:"ca_provision_pending,omitempty"`
	CAProvisionStore      string            `json:"ca_provision_store,omitempty"`
	Generation            uint64            `json:"generation"`
	CAPublishedGeneration uint64            `json:"ca_published_generation,omitempty"`
	DesiredRunning        bool              `json:"desired_running"`
	GuestBootID           string            `json:"guest_boot_id,omitempty"`
	Processes             []ProcessIdentity `json:"processes"`
	//exhaustruct:optional
	Intent IntentKind `json:"intent,omitzero"`
	//exhaustruct:optional
	TransitionID uint64 `json:"transition_id,omitzero"`
	// ControlToken belongs only to GuestBootID and must not appear in diagnostics.
	//exhaustruct:optional
	ControlToken [32]byte `json:"control_token,omitzero"`
	// DataDiskInit marks a data disk the host created that the guest may format until its first readiness.
	//exhaustruct:optional
	DataDiskInit *DataDiskIdentity `json:"data_disk_init,omitempty"`
}

// Paths are the private files and directories for one host VM.
type Paths struct {
	Dir         string
	State       string
	DataDisk    string
	Console     string
	Journal     string
	CADirectory string
}

// VMs stores host VM state below <state>/hosts.
type VMs struct {
	dir string
}

// NewVMs returns a host VM state repository below stateDir.
func NewVMs(stateDir string) VMs {
	return VMs{dir: filepath.Join(stateDir, "hosts")}
}

// Paths returns the paths for name after validating the host name.
func (repository VMs) Paths(name string) (Paths, error) {
	if err := validateName(name); err != nil {
		return Paths{}, err
	}

	dir := filepath.Join(repository.dir, name)

	return Paths{
		Dir:         dir,
		State:       filepath.Join(dir, vmStateName),
		DataDisk:    filepath.Join(dir, dataDiskName),
		Console:     filepath.Join(dir, consoleName),
		Journal:     filepath.Join(dir, journalName),
		CADirectory: filepath.Join(dir, caDirectoryName),
	}, nil
}

// EnsureHost creates private state and CA directories for name.
func (repository VMs) EnsureHost(ctx context.Context, name string) (Paths, error) {
	if err := ctx.Err(); err != nil {
		return Paths{}, fmt.Errorf("create host VM state: %w", err)
	}

	paths, err := repository.Paths(name)
	if err != nil {
		return Paths{}, err
	}

	if err := ensurePrivateDirectory(repository.dir); err != nil {
		return Paths{}, fmt.Errorf("create host VM state root: %w", err)
	}

	if err := ensurePrivateDirectory(paths.Dir); err != nil {
		return Paths{}, fmt.Errorf("create state for host VM %q: %w", name, err)
	}

	if err := ensurePrivateDirectory(paths.CADirectory); err != nil {
		return Paths{}, fmt.Errorf("create CA directory for host VM %q: %w", name, err)
	}

	return paths, nil
}

// DataDiskIdentity identifies a data disk file independently of its path.
type DataDiskIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

// DataDiskIdentityOf returns the filesystem identity of the data disk at path.
func DataDiskIdentityOf(path string) (DataDiskIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return DataDiskIdentity{}, fmt.Errorf("stat data disk %q: %w", path, err)
	}

	return identityOf(info)
}

func identityOf(info os.FileInfo) (DataDiskIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return DataDiskIdentity{}, errors.New("read data disk identity: unsupported file metadata")
	}

	return DataDiskIdentity{Device: dataDiskDevice(stat.Dev), Inode: stat.Ino}, nil
}

// CreateDataDisk creates a sparse data disk whose virtual size is capBytes.
func (repository VMs) CreateDataDisk(ctx context.Context, name string, capBytes int64) (DataDiskIdentity, error) {
	if capBytes <= 0 || capBytes > maxDataDiskBytes {
		return DataDiskIdentity{}, fmt.Errorf(
			"data disk cap must be between 1 and %d bytes, got %d",
			maxDataDiskBytes,
			capBytes,
		)
	}

	paths, err := repository.EnsureHost(ctx, name)
	if err != nil {
		return DataDiskIdentity{}, err
	}

	file, err := os.OpenFile(paths.DataDisk, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return DataDiskIdentity{}, fmt.Errorf("create data disk for host VM %q: %w", name, err)
	}

	if err := file.Truncate(capBytes); err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(file, paths.DataDisk, fmt.Errorf("set data disk cap: %w", err))
	}

	if err := file.Sync(); err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(file, paths.DataDisk, fmt.Errorf("sync data disk: %w", err))
	}

	info, err := file.Stat()
	if err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(file, paths.DataDisk, fmt.Errorf("stat created data disk: %w", err))
	}

	identity, err := identityOf(info)
	if err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(file, paths.DataDisk, err)
	}

	if err := file.Close(); err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(nil, paths.DataDisk, fmt.Errorf("close data disk: %w", err))
	}

	if err := SyncDirectory(paths.Dir); err != nil {
		return DataDiskIdentity{}, cleanupDataDisk(nil, paths.DataDisk, fmt.Errorf("sync data disk directory: %w", err))
	}

	return identity, nil
}

func cleanupDataDisk(file *os.File, path string, cause error) error {
	var closeErr error
	if file != nil {
		closeErr = file.Close()
	}

	return errors.Join(cause, closeErr, os.Remove(path))
}

// Load reads and validates one host VM's durable state.
func (repository VMs) Load(ctx context.Context, name string) (VM, error) {
	if err := ctx.Err(); err != nil {
		return VM{}, fmt.Errorf("load host VM state: %w", err)
	}

	paths, err := repository.Paths(name)
	if err != nil {
		return VM{}, err
	}

	file, err := os.Open(paths.State)
	if errors.Is(err, os.ErrNotExist) {
		return VM{}, fmt.Errorf("%w: %s", ErrNotFound, paths.State)
	}

	if err != nil {
		return VM{}, fmt.Errorf("open host VM state %s: %w", paths.State, err)
	}

	defer func() {
		_ = file.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(file, maxVMStateBytes+1))
	if err != nil {
		return VM{}, fmt.Errorf("read host VM state %s: %w", paths.State, err)
	}

	if len(data) > maxVMStateBytes {
		return VM{}, fmt.Errorf("parse host VM state %s: state exceeds the %d-byte limit", paths.State, maxVMStateBytes)
	}

	vm, err := parseVM(data)
	if err != nil {
		return VM{}, fmt.Errorf("parse host VM state %s: %w", paths.State, err)
	}

	return vm, nil
}

// Write atomically replaces one host VM's durable state.
func (repository VMs) Write(ctx context.Context, name string, vm VM) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write host VM state: %w", err)
	}

	if err := validateVM(vm); err != nil {
		return fmt.Errorf("write host VM state for %q: %w", name, err)
	}

	paths, err := repository.EnsureHost(ctx, name)
	if err != nil {
		return err
	}

	data, err := json.Marshal(vm)
	if err != nil {
		return fmt.Errorf("encode host VM state for %q: %w", name, err)
	}

	data = append(data, '\n')
	if err := AtomicWrite(paths.State, data); err != nil {
		return fmt.Errorf("write host VM state for %q: %w", name, err)
	}

	return nil
}

// Names returns host names that have private state directories.
func (repository VMs) Names(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("list host VM state: %w", err)
	}

	entries, err := os.ReadDir(repository.dir)
	if errors.Is(err, os.ErrNotExist) {
		return []string{}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list host VM state: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		if err := validateName(entry.Name()); err != nil {
			return nil, fmt.Errorf("invalid host VM state directory %q: %w", entry.Name(), err)
		}

		names = append(names, entry.Name())
	}

	slices.Sort(names)

	return names, nil
}

// Remove permanently removes one private host VM state directory.
func (repository VMs) Remove(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("remove host VM state: %w", err)
	}

	paths, err := repository.Paths(name)
	if err != nil {
		return err
	}

	info, err := os.Lstat(paths.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotFound, paths.Dir)
	}

	if err != nil {
		return fmt.Errorf("inspect host VM state %s: %w", paths.Dir, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("host VM state path %s is not a directory", paths.Dir)
	}

	if err := os.RemoveAll(paths.Dir); err != nil {
		return fmt.Errorf("remove host VM state %s: %w", paths.Dir, err)
	}

	if err := SyncDirectory(repository.dir); err != nil {
		return fmt.Errorf("sync host VM state root: %w", err)
	}

	return nil
}

// CaptureProcess records the current identity of pid for a supervisor generation.
func CaptureProcess(pid int, kind ProcessKind, generation uint64) (ProcessIdentity, error) {
	if err := validateProcessKind(kind); err != nil {
		return ProcessIdentity{}, err
	}

	if generation == 0 {
		return ProcessIdentity{}, errors.New("process generation must be positive")
	}

	startTime, executable, bootSession, err := inspectProcess(pid)
	if err != nil {
		return ProcessIdentity{}, err
	}

	return ProcessIdentity{
		Kind:        kind,
		PID:         pid,
		StartTime:   startTime,
		Executable:  executable,
		Generation:  generation,
		BootSession: bootSession,
	}, nil
}

// VerifyProcess checks that identity still names the same process in the same host boot.
func VerifyProcess(identity ProcessIdentity) error {
	if err := validateProcess(identity); err != nil {
		return fmt.Errorf("%w: %w", ErrProcessChanged, err)
	}

	startTime, executable, bootSession, err := inspectProcess(identity.PID)
	if err != nil {
		return fmt.Errorf("%w: inspect PID %d: %w", ErrProcessChanged, identity.PID, err)
	}

	if startTime != identity.StartTime {
		return fmt.Errorf("%w: PID %d start time changed", ErrProcessChanged, identity.PID)
	}

	if executable != identity.Executable {
		return fmt.Errorf(
			"%w: PID %d executable changed from %q to %q",
			ErrProcessChanged,
			identity.PID,
			identity.Executable,
			executable,
		)
	}

	if bootSession != identity.BootSession {
		return fmt.Errorf("%w: host boot session changed", ErrProcessChanged)
	}

	return nil
}

func parseVM(data []byte) (VM, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return VM{}, errors.New("state is empty")
	}

	var vm VM
	if err := json.Unmarshal(data, &vm, json.RejectUnknownMembers(true)); err != nil {
		return VM{}, fmt.Errorf("decode JSON: %w", err)
	}

	if err := validateVM(vm); err != nil {
		return VM{}, err
	}

	return vm, nil
}

func validateVM(vm VM) error {
	if vm.Generation == 0 {
		return errors.New("generation must be positive")
	}

	if err := validateIntent(vm); err != nil {
		return err
	}

	if !vm.CAProvisionPending && vm.CAProvisionStore != "" {
		return errors.New("CA provision store requires a pending provision transition")
	}

	if vm.CAProvisionStore != "" &&
		vm.CAProvisionStore != "file" &&
		vm.CAProvisionStore != "keychain" {
		return fmt.Errorf("CA provision store %q is invalid", vm.CAProvisionStore)
	}

	seen := make(map[ProcessKind]struct{}, len(vm.Processes))
	for index, process := range vm.Processes {
		if err := validateProcess(process); err != nil {
			return fmt.Errorf("process %d: %w", index, err)
		}

		if process.Generation != vm.Generation {
			return fmt.Errorf(
				"process %d generation %d does not match VM generation %d",
				index,
				process.Generation,
				vm.Generation,
			)
		}

		if _, ok := seen[process.Kind]; ok {
			return fmt.Errorf("duplicate process kind %q", process.Kind)
		}

		seen[process.Kind] = struct{}{}
	}

	if _, ok := seen[ProcessVM]; vm.Intent == IntentIdleStop && !ok {
		return errors.New("idle stop intent requires the outgoing VM process identity")
	}

	return nil
}

func validateIntent(vm VM) error {
	if vm.GuestBootID == "" && vm.ControlToken != [32]byte{} {
		return errors.New("control token requires a guest boot identity")
	}

	switch vm.Intent {
	case "":
		return nil
	case IntentIdleStop:
		if vm.DesiredRunning || vm.GuestBootID == "" {
			return errors.New("idle stop intent requires a stopped target and a guest boot identity")
		}
	case IntentWake:
		if !vm.DesiredRunning {
			return errors.New("wake intent requires a running target")
		}
	default:
		return errors.New("unknown lifecycle intent")
	}

	if vm.TransitionID == 0 {
		return errors.New("lifecycle intent requires a transition identity")
	}

	return nil
}

func validateProcess(process ProcessIdentity) error {
	if err := validateProcessKind(process.Kind); err != nil {
		return err
	}

	if process.PID <= 0 {
		return fmt.Errorf("PID must be positive, got %d", process.PID)
	}

	if process.StartTime == 0 {
		return errors.New("process start time must be positive")
	}

	if !filepath.IsAbs(process.Executable) {
		return fmt.Errorf("process executable must be absolute: %q", process.Executable)
	}

	if process.Generation == 0 {
		return errors.New("process generation must be positive")
	}

	if process.BootSession == "" {
		return errors.New("process boot session is empty")
	}

	return nil
}

func validateProcessKind(kind ProcessKind) error {
	switch kind {
	case ProcessVM, ProcessNetkeep:
		return nil
	default:
		return fmt.Errorf("unknown process kind %q", kind)
	}
}

func validateName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid host VM name %q", name)
	}

	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, '\x00') {
		return fmt.Errorf("invalid host VM name %q", name)
	}

	for _, character := range name {
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' {
			continue
		}

		return fmt.Errorf("invalid host VM name %q", name)
	}

	if name[0] == '-' || name[len(name)-1] == '-' {
		return fmt.Errorf("invalid host VM name %q", name)
	}

	return nil
}

func ensurePrivateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create private directory %s: %w", path, err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect private directory %s: %w", path, err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("path must be a directory, not a symlink")
	}

	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("directory %s has mode %04o, want 0700", path, info.Mode().Perm())
	}

	return nil
}

// AtomicWrite replaces a file with synced contents and syncs its parent directory.
func AtomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)

	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary state file: %w", err)
	}

	tempPath := temp.Name()
	removeTemp := true

	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set temporary state file mode: %w", err)
	}

	if err := writeFull(temp, data); err != nil {
		_ = temp.Close()
		return err
	}

	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync temporary state file: %w", err)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary state file: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace state file: %w", err)
	}

	removeTemp = false

	if err := SyncDirectory(dir); err != nil {
		return fmt.Errorf("sync state directory: %w", err)
	}

	return nil
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write state file: %w", err)
		}

		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}

// SyncDirectory persists changes to directory entries.
func SyncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}

	syncErr := dir.Sync()
	closeErr := dir.Close()

	return errors.Join(syncErr, closeErr)
}
