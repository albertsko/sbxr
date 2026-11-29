// Package secretstore reads and writes exact macOS Keychain items without user interaction.
package secretstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout    = 5 * time.Second
	helperName        = "sbxr-keychain-helper"
	maxHelperResponse = 1 << 20

	failureMissing          = "missing"
	failureLocked           = "locked"
	failureApprovalRequired = "approval_required"
	failureUnavailable      = "unavailable"
	failureTimeout          = "timeout"
	failureExists           = "exists"
	failureAmbiguous        = "ambiguous"
	failureClosed           = "closed"
)

// Options configures a native secret store.
type Options struct {
	Namespace string
	Timeout   time.Duration
}

// Failure is a safe secret-store failure.
type Failure struct { //nolint:errname // The frozen Stage 4 API names this safe error Failure.
	Code string
}

// Error returns a static error that contains no provider data.
func (failure *Failure) Error() string {
	switch failure.Code {
	case failureMissing, failureLocked, failureApprovalRequired, failureUnavailable,
		failureTimeout, failureExists, failureAmbiguous, failureClosed:
		return "secret store: " + failure.Code
	default:
		return "secret store failure"
	}
}

// Store accesses generic-password items through a killable private helper.
type Store struct {
	mu sync.RWMutex

	namespace    string
	timeout      time.Duration
	helperPath   string
	keychainPath string
	closed       bool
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
	helperPath, err := installedHelperPath()
	if err != nil {
		return nil, &Failure{Code: failureUnavailable}
	}

	return openWithHelper(ctx, opts, helperPath, "")
}

func openWithHelper(
	ctx context.Context,
	opts Options,
	helperPath string,
	keychainPath string,
) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, contextFailure(err)
	}

	if err := validateOptions(opts); err != nil {
		return nil, err
	}

	if err := validateHelper(helperPath); err != nil {
		return nil, &Failure{Code: failureUnavailable}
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
	store.mu.RUnlock()

	requestData, err := json.Marshal(request)
	if err != nil {
		return helperResponse{}, &Failure{Code: failureUnavailable}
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

		return helperResponse{}, &Failure{Code: failureUnavailable}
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

func installedHelperPath() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find current executable: %w", err)
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", fmt.Errorf("resolve current executable: %w", err)
	}

	return filepath.Clean(
		filepath.Join(filepath.Dir(executable), "..", "libexec", "sbxr", helperName),
	), nil
}

func validateHelper(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("secret store helper path must be absolute")
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect secret store helper: %w", err)
	}

	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("secret store helper is not a regular file")
	}

	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("secret store helper is not executable")
	}

	return nil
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
