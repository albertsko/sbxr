// Package secretstore reads and writes exact macOS Keychain items without user interaction.
package secretstore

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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	defaultTimeout       = 5 * time.Second
	helperName           = "sbxr-keychain-helper"
	maxHelperResponse    = 1 << 20
	helperVersion        = "2"
	helperProtocol       = 1
	helperSHA256         = "d998ce723e7dd87389f544ed7f736c5a9d7eac4844cdddeb89b5f73d66ae6b27"
	supportedProtocolMin = 1
	supportedProtocolMax = 1

	failureMissing          = "missing"
	failureLocked           = "locked"
	failureApprovalRequired = "approval_required"
	failureHelperIntegrity  = "helper_integrity"
	failureProtocolMismatch = "protocol_mismatch"
	failureLaunch           = "launch_failure"
	failureUnavailable      = "unavailable"
	failureTimeout          = "timeout"
	failureExists           = "exists"
	failureAmbiguous        = "ambiguous"
	failureClosed           = "closed"
)

// Options configures a native secret store.
type Options struct {
	Namespace    string
	KeychainPath string
	Timeout      time.Duration
}

// HelperInfo describes the public pinned helper artifact.
type HelperInfo struct {
	Path     string
	Version  string
	Digest   string
	Protocol int
}

// Failure is a safe secret-store failure.
type Failure struct { //nolint:errname // The frozen Stage 4 API names this safe error Failure.
	Code string
}

// Error returns a static error that contains no provider data.
func (failure *Failure) Error() string {
	switch failure.Code {
	case failureMissing, failureLocked, failureApprovalRequired, failureUnavailable,
		failureTimeout, failureExists, failureAmbiguous, failureClosed,
		failureHelperIntegrity, failureProtocolMismatch, failureLaunch:
		return failureMessage(failure.Code)
	default:
		return "secret store failure"
	}
}

// ReasonCode returns the static provider-independent reason.
func (failure *Failure) ReasonCode() string {
	return failure.Code
}

// Store accesses generic-password items through a killable private helper.
type Store struct {
	mu sync.RWMutex

	namespace    string
	timeout      time.Duration
	helperPath   string
	helper       helperArtifact
	keychainPath string
	closed       bool
}

type helperArtifact struct {
	version  string
	digest   string
	protocol int
	owner    uint32
}

type helperRequest struct {
	Operation    string `json:"operation"`
	KeychainPath string `json:"keychain_path,omitempty"`
	Service      string `json:"service"`
	Account      string `json:"account"`
	Value        []byte `json:"value,omitempty"`
}

type helperResponse struct {
	Code  string `json:"code,omitempty"`
	Value []byte `json:"value,omitempty"`
}

// Open opens the installed native secret-store helper.
func Open(ctx context.Context, opts Options) (*Store, error) {
	info, artifact, err := installedHelper()
	if err != nil {
		return nil, err
	}

	return open(ctx, opts, info.Path, opts.KeychainPath, artifact)
}

func openWithHelper(
	ctx context.Context,
	opts Options,
	helperPath string,
	keychainPath string,
) (*Store, error) {
	artifact, err := testHelperArtifact(helperPath)
	if err != nil {
		return nil, err
	}

	return open(ctx, opts, helperPath, keychainPath, artifact)
}

func open(
	ctx context.Context,
	opts Options,
	helperPath string,
	keychainPath string,
	artifact helperArtifact,
) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextFailure(err)
	}

	if err := validateOptions(opts); err != nil {
		return nil, err
	}

	if err := validateHelper(helperPath, artifact); err != nil {
		return nil, err
	}

	if keychainPath != "" && !filepath.IsAbs(keychainPath) {
		return nil, errors.New("secret store test keychain path must be absolute")
	}

	timeout := opts.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}

	return &Store{
		mu:           sync.RWMutex{},
		namespace:    opts.Namespace,
		timeout:      timeout,
		helperPath:   helperPath,
		helper:       artifact,
		keychainPath: keychainPath,
		closed:       false,
	}, nil
}

// Read returns the value of one exact service and account pair.
func (store *Store) Read(
	ctx context.Context,
	service string,
	account string,
) ([]byte, error) {
	if err := validatePair(service, account); err != nil {
		return nil, err
	}

	response, err := store.call(ctx, helperRequest{
		Operation:    "read",
		KeychainPath: store.keychainPath,
		Service:      service,
		Account:      account,
		Value:        nil,
	})
	if err != nil {
		return nil, err
	}

	return bytes.Clone(response.Value), nil
}

// Create exclusively creates one daemon-owned item.
func (store *Store) Create(
	ctx context.Context,
	service string,
	account string,
	value []byte,
) error {
	if err := store.validateOwnedPair(service, account); err != nil {
		return err
	}

	if len(value) == 0 {
		return errors.New("secret store value is empty")
	}

	_, err := store.call(ctx, helperRequest{
		Operation:    "create",
		KeychainPath: store.keychainPath,
		Service:      service,
		Account:      account,
		Value:        bytes.Clone(value),
	})

	return err
}

// Delete deletes one daemon-owned exact item.
func (store *Store) Delete(
	ctx context.Context,
	service string,
	account string,
) error {
	if err := store.validateOwnedPair(service, account); err != nil {
		return err
	}

	_, err := store.call(ctx, helperRequest{
		Operation:    "delete",
		KeychainPath: store.keychainPath,
		Service:      service,
		Account:      account,
		Value:        nil,
	})

	return err
}

// Check verifies that one exact item is currently readable without UI.
func (store *Store) Check(
	ctx context.Context,
	service string,
	account string,
) error {
	if err := validatePair(service, account); err != nil {
		return err
	}

	_, err := store.call(ctx, helperRequest{
		Operation:    "check",
		KeychainPath: store.keychainPath,
		Service:      service,
		Account:      account,
		Value:        nil,
	})

	return err
}

// Close prevents further calls.
func (store *Store) Close() error {
	store.mu.Lock()
	defer store.mu.Unlock()

	store.closed = true

	return nil
}

func (store *Store) call(
	ctx context.Context,
	request helperRequest,
) (helperResponse, error) {
	store.mu.RLock()

	if store.closed {
		store.mu.RUnlock()
		return helperResponse{}, &Failure{Code: failureClosed}
	}

	timeout := store.timeout
	helperPath := store.helperPath
	helper := store.helper
	store.mu.RUnlock()

	if err := validateHelper(helperPath, helper); err != nil {
		return helperResponse{}, err
	}

	requestData, err := json.Marshal(request)
	if err != nil {
		return helperResponse{}, &Failure{Code: failureLaunch}
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(callCtx, helperPath)
	command.Env = []string{}
	command.Stdin = bytes.NewReader(requestData)
	command.Stderr = io.Discard
	command.WaitDelay = 250 * time.Millisecond

	var output limitedBuffer

	command.Stdout = &output

	if err := command.Run(); err != nil {
		if callCtx.Err() != nil {
			return helperResponse{}, contextFailure(callCtx.Err())
		}

		if errors.Is(err, exec.ErrWaitDelay) {
			return helperResponse{}, &Failure{Code: failureUnavailable}
		}

		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return helperResponse{}, &Failure{Code: failureUnavailable}
		}

		return helperResponse{}, &Failure{Code: failureLaunch}
	}

	var response helperResponse
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		return helperResponse{}, &Failure{Code: failureUnavailable}
	}

	if response.Code != "" {
		return helperResponse{}, &Failure{Code: response.Code}
	}

	return response, nil
}

func (store *Store) validateOwnedPair(service string, account string) error {
	if err := validatePair(service, account); err != nil {
		return err
	}

	if service != store.namespace && !strings.HasPrefix(service, store.namespace+".") {
		return errors.New("secret store service is outside the owned namespace")
	}

	return nil
}

func validateOptions(opts Options) error {
	if opts.Namespace == "" || len(opts.Namespace) > 255 {
		return errors.New("secret store namespace is invalid")
	}

	for _, character := range opts.Namespace {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '.' || character == '_' || character == '-' {
			continue
		}

		return errors.New("secret store namespace is invalid")
	}

	if opts.Timeout < 0 {
		return errors.New("secret store timeout is negative")
	}

	return nil
}

func validatePair(service string, account string) error {
	if service == "" || account == "" {
		return errors.New("secret store service and account must be nonempty")
	}

	if strings.ContainsRune(service, '\x00') || strings.ContainsRune(account, '\x00') {
		return errors.New("secret store service or account contains NUL")
	}

	return nil
}

// InstalledHelper returns the expected helper path and pinned public identity.
func InstalledHelper() (HelperInfo, error) {
	info, _, err := installedHelper()

	return info, err
}

// InspectInstalledHelper verifies and returns the installed helper's public identity.
func InspectInstalledHelper() (HelperInfo, error) {
	info, artifact, err := installedHelper()
	if err != nil {
		return HelperInfo{}, err
	}

	if err := validateHelper(info.Path, artifact); err != nil {
		return info, err
	}

	return info, nil
}

func installedHelper() (HelperInfo, helperArtifact, error) {
	executable, err := os.Executable()
	if err != nil {
		return HelperInfo{}, helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return HelperInfo{}, helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	info, err := os.Lstat(executable)
	if err != nil {
		return HelperInfo{}, helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	owner, ok := fileOwner(info)
	if !ok {
		return HelperInfo{}, helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	path := filepath.Clean(
		filepath.Join(filepath.Dir(executable), "..", "libexec", "sbxr", helperName),
	)
	public := HelperInfo{
		Path:     path,
		Version:  helperVersion,
		Digest:   helperSHA256,
		Protocol: helperProtocol,
	}
	artifact := helperArtifact{
		version:  helperVersion,
		digest:   helperSHA256,
		protocol: helperProtocol,
		owner:    owner,
	}

	return public, artifact, nil
}

func testHelperArtifact(path string) (helperArtifact, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	owner, ok := fileOwner(info)
	if !ok {
		return helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	digest, err := fileSHA256(path)
	if err != nil {
		return helperArtifact{}, &Failure{Code: failureHelperIntegrity}
	}

	return helperArtifact{
		version:  "test",
		digest:   digest,
		protocol: helperProtocol,
		owner:    owner,
	}, nil
}

func validateHelper(path string, artifact helperArtifact) error {
	if artifact.protocol < supportedProtocolMin || artifact.protocol > supportedProtocolMax {
		return &Failure{Code: failureProtocolMismatch}
	}

	if !filepath.IsAbs(path) {
		return &Failure{Code: failureHelperIntegrity}
	}

	info, err := os.Lstat(path)
	if err != nil {
		return &Failure{Code: failureHelperIntegrity}
	}

	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return &Failure{Code: failureHelperIntegrity}
	}

	if info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return &Failure{Code: failureHelperIntegrity}
	}

	owner, ok := fileOwner(info)
	if !ok || owner != artifact.owner {
		return &Failure{Code: failureHelperIntegrity}
	}

	if err := validateParentDirectories(path, owner); err != nil {
		return err
	}

	digest, err := fileSHA256(path)
	if err != nil || digest != artifact.digest {
		return &Failure{Code: failureHelperIntegrity}
	}

	return nil
}

// adminGroupID is the macOS admin group. Apple's default sudoers lets its members act as root,
// and a standard Homebrew prefix makes its Cellar mode 0775 with this group.
const adminGroupID = 80

func validateParentDirectories(path string, owner uint32) error {
	current := filepath.Dir(path)

	for {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return &Failure{Code: failureHelperIntegrity}
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !trustedParentDirectory(info.Mode(), stat.Uid, stat.Gid, owner) {
			return &Failure{Code: failureHelperIntegrity}
		}

		// The admin-group exception must not widen access through an ACL.
		if info.Mode().Perm()&0o020 != 0 {
			hasACL, err := hasExtendedACL(current)
			if err != nil || hasACL {
				return &Failure{Code: failureHelperIntegrity}
			}
		}

		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}

		current = parent
	}
}

// trustedParentDirectory reports whether only root, the helper owner, or the admin group
// can replace entries in a directory with this owner, group and mode.
func trustedParentDirectory(mode os.FileMode, uid, gid, owner uint32) bool {
	if uid != 0 && uid != owner {
		return false
	}

	perm := mode.Perm()
	if perm&0o002 != 0 {
		return false
	}

	return perm&0o020 == 0 || gid == adminGroupID
}

// hasExtendedACL reports whether path itself, not a symlink target, carries an ACL.
// It reads ATTR_CMN_EXTENDED_SECURITY with getattrlist(2) through libSystem.
func hasExtendedACL(path string) (bool, error) {
	pathBytes, err := unix.BytePtrFromString(path)
	if err != nil {
		return false, fmt.Errorf("encode path: %w", err)
	}

	request := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Reserved:    0,
		Commonattr:  unix.ATTR_CMN_EXTENDED_SECURITY,
		Volattr:     0,
		Dirattr:     0,
		Fileattr:    0,
		Forkattr:    0,
	}

	// The reply is a uint32 total length, then an attrreference_t: int32 offset, uint32 length.
	reply := make([]byte, 4096)

	if err := getattrlist(pathBytes, &request, reply, unix.FSOPT_NOFOLLOW); err != nil {
		return false, fmt.Errorf("getattrlist %s: %w", path, err)
	}

	if binary.LittleEndian.Uint32(reply[:4]) < 12 {
		return false, fmt.Errorf("getattrlist %s: short reply", path)
	}

	return binary.LittleEndian.Uint32(reply[8:12]) != 0, nil
}

func fileOwner(info os.FileInfo) (uint32, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}

	return stat.Uid, true
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open helper artifact: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash helper artifact: %w", err)
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func failureMessage(code string) string {
	switch code {
	case failureLocked:
		return "The selected keychain is locked. Unlock it outside sbxr, then retry."
	case failureApprovalRequired:
		return "The keychain did not authorize the installed sbxr helper. Check the item's access policy outside sbxr, or choose a file source. sbxr will not request approval."
	case failureHelperIntegrity:
		return "The installed keychain helper is missing or differs from the expected artifact. Reinstall a verified supported package."
	case failureProtocolMismatch:
		return "The installed keychain helper uses an unsupported protocol. Reinstall a verified supported package."
	case failureLaunch:
		return "The installed keychain helper could not be launched. Check platform policy and reinstall a verified supported package."
	case failureMissing:
		return "The selected keychain item is missing."
	case failureTimeout:
		return "The keychain operation timed out without requesting approval."
	case failureUnavailable:
		return "The selected keychain is unavailable."
	case failureExists:
		return "The sbxr-owned keychain item already exists."
	case failureAmbiguous:
		return "The keychain authorization state is unavailable."
	case failureClosed:
		return "The keychain store is closed."
	default:
		return "secret store failure"
	}
}

func contextFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Failure{Code: failureTimeout}
	}

	return fmt.Errorf("secret store context ended: %w", err)
}

type limitedBuffer struct {
	buffer bytes.Buffer
}

func (buffer *limitedBuffer) Write(data []byte) (int, error) {
	if buffer.buffer.Len()+len(data) > maxHelperResponse {
		return 0, errors.New("secret store helper response is too large")
	}

	written, err := buffer.buffer.Write(data)
	if err != nil {
		return written, fmt.Errorf("buffer secret store helper response: %w", err)
	}

	return written, nil
}

func (buffer *limitedBuffer) Bytes() []byte {
	return buffer.buffer.Bytes()
}
