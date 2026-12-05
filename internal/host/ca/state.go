package ca

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	diskVersion       = 1
	stateFileName     = "state.json"
	journalFileName   = "transition.json"
	provisionedMarker = "provisioned"
	currentPublicName = "ca.pem"
	maxStateBytes     = 1 << 20
)

type diskState struct {
	Version            int    `json:"version"`
	HostID             string `json:"host_id"`
	ActiveStore        string `json:"active_store"`
	DesiredStore       string `json:"desired_store"`
	Generation         uint64 `json:"generation"`
	Fingerprint        string `json:"fingerprint"`
	PEM                []byte `json:"pem"`
	Phase              string `json:"phase"`
	Reason             string `json:"reason,omitempty"`
	PreviousStore      string `json:"previous_store,omitempty"`
	PreviousGeneration uint64 `json:"previous_generation,omitempty"`
}

type transitionJournal struct {
	Version          int    `json:"version"`
	Operation        string `json:"operation"`
	SourceStore      string `json:"source_store,omitempty"`
	SourceGeneration uint64 `json:"source_generation,omitempty"`
	TargetStore      string `json:"target_store,omitempty"`
	TargetGeneration uint64 `json:"target_generation,omitempty"`
	Fingerprint      string `json:"fingerprint"`
	PEM              []byte `json:"pem"`
}

func readState(dir string) (diskState, error) {
	var state diskState
	if err := readJSONFile(filepath.Join(dir, stateFileName), &state); err != nil {
		return diskState{}, err
	}

	if err := validateState(state); err != nil {
		return diskState{}, err
	}

	return state, nil
}

func writeState(dir string, state diskState) error {
	if err := validateState(state); err != nil {
		return err
	}

	return writeJSONFile(filepath.Join(dir, stateFileName), state, 0o600)
}

func readJournal(dir string) (transitionJournal, error) {
	var journal transitionJournal
	if err := readJSONFile(filepath.Join(dir, journalFileName), &journal); err != nil {
		return transitionJournal{}, err
	}

	if err := validateJournal(journal); err != nil {
		return transitionJournal{}, err
	}

	return journal, nil
}

func writeJournal(dir string, journal transitionJournal) error {
	if err := validateJournal(journal); err != nil {
		return err
	}

	return writeJSONFile(filepath.Join(dir, journalFileName), journal, 0o600)
}

func removeJournal(dir string) error {
	path := filepath.Join(dir, journalFileName)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove CA transition journal: %w", err)
	}

	return syncDirectory(dir)
}

func writeProvisionedMarker(dir string, hostID string) error {
	path := filepath.Join(dir, provisionedMarker)

	fd, err := unix.Open(
		path,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0o600,
	)
	if err != nil {
		return fmt.Errorf("create CA provisioned marker: %w", err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("create CA provisioned marker: invalid file descriptor")
	}

	if err := writeAll(file, []byte(hostID+"\n")); err != nil {
		closeErr := file.Close()
		removeErr := os.Remove(path)

		return errors.Join(
			fmt.Errorf("write CA provisioned marker: %w", err),
			closeErr,
			removeErr,
		)
	}

	if err := file.Sync(); err != nil {
		closeErr := file.Close()
		removeErr := os.Remove(path)

		return errors.Join(
			fmt.Errorf("sync CA provisioned marker: %w", err),
			closeErr,
			removeErr,
		)
	}

	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close CA provisioned marker: %w", err)
	}

	return syncDirectory(dir)
}

func verifyProvisionedMarker(dir string, hostID string) error {
	path := filepath.Join(dir, provisionedMarker)

	data, err := readCheckedFile(path, 0o600)
	if err != nil {
		return err
	}

	if string(data) != hostID+"\n" {
		return errors.New("CA provisioned marker belongs to another host VM")
	}

	return nil
}

func removeProvisionedMarker(dir string) error {
	path := filepath.Join(dir, provisionedMarker)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove CA provisioned marker: %w", err)
	}

	return syncDirectory(dir)
}

func requireNeverProvisioned(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("inspect never-provisioned CA state: %w", err)
	}

	for _, entry := range entries {
		switch entry.Name() {
		case provisionedMarker, stateFileName, journalFileName:
			return errors.New("CA state is not positively never provisioned")
		default:
			continue
		}
	}

	return nil
}

func writePublic(dir string, state diskState) error {
	generationPath := filepath.Join(
		dir,
		"ca-"+strconv.FormatUint(state.Generation, 10)+".pem",
	)
	if err := atomicWrite(generationPath, state.PEM, 0o644); err != nil {
		return fmt.Errorf("write generation public CA: %w", err)
	}

	if err := atomicWrite(
		filepath.Join(dir, currentPublicName),
		state.PEM,
		0o644,
	); err != nil {
		return fmt.Errorf("write current public CA: %w", err)
	}

	return nil
}

func readPublic(dir string, state diskState) (Public, error) {
	current, err := readCheckedFile(filepath.Join(dir, currentPublicName), 0o644)
	if err != nil {
		return Public{}, err
	}

	generationPath := filepath.Join(
		dir,
		"ca-"+strconv.FormatUint(state.Generation, 10)+".pem",
	)

	generation, err := readCheckedFile(generationPath, 0o644)
	if err != nil {
		return Public{}, err
	}

	if !bytes.Equal(current, state.PEM) || !bytes.Equal(generation, state.PEM) {
		return Public{}, errors.New("public CA files do not match durable state")
	}

	certificate, err := parseCertificate(state.PEM)
	if err != nil {
		return Public{}, err
	}

	sum := sha256.Sum256(certificate.Raw)

	fingerprint := strings.ToUpper(hex.EncodeToString(sum[:]))
	if fingerprint != state.Fingerprint {
		return Public{}, errors.New("public CA fingerprint does not match durable state")
	}

	return Public{
		HostID:      state.HostID,
		Store:       state.ActiveStore,
		Fingerprint: state.Fingerprint,
		Generation:  state.Generation,
		PEM:         bytes.Clone(state.PEM),
	}, nil
}

func ensurePublicDirectory(path string) error {
	//nolint:gosec // This directory contains only public CA certificates.
	if err := os.MkdirAll(
		path,
		0o755,
	); err != nil {
		return fmt.Errorf("create public CA directory: %w", err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect public CA directory: %w", err)
	}

	if !info.IsDir() ||
		info.Mode()&os.ModeSymlink != 0 ||
		info.Mode().Perm()&0o022 != 0 {
		return errors.New("public CA directory permits unsafe replacement")
	}

	return nil
}

func removePublicFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list public CA directory: %w", err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if name != currentPublicName &&
			(!strings.HasPrefix(name, "ca-") || !strings.HasSuffix(name, ".pem")) {
			continue
		}

		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return errors.New("public CA path is not a regular file")
		}

		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("remove public CA file: %w", err)
		}
	}

	return syncDirectory(dir)
}

func removeLifecycleFiles(dir string) error {
	for _, name := range []string{stateFileName, journalFileName, provisionedMarker} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil &&
			!errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove CA lifecycle file: %w", err)
		}
	}

	return syncDirectory(dir)
}

func writeJSONFile(path string, value any, mode os.FileMode) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode CA lifecycle state: %w", err)
	}

	data = append(data, '\n')

	return atomicWrite(path, data, mode)
}

func readJSONFile(path string, value any) error {
	data, err := readCheckedFile(path, 0o600)
	if err != nil {
		return err
	}

	return decodeJSON(data, value)
}

func decodeJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("decode CA lifecycle state: %w", err)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("decode CA lifecycle state: trailing JSON")
		}

		return fmt.Errorf("decode CA lifecycle state: %w", err)
	}

	return nil
}

func readCheckedFile(path string, mode os.FileMode) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open CA lifecycle file: %w", err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return nil, errors.New("open CA lifecycle file: invalid file descriptor")
	}
	defer func() {
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect CA lifecycle file: %w", err)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok ||
		!info.Mode().IsRegular() ||
		info.Mode().Perm() != mode ||
		stat.Uid != effectiveUID() ||
		stat.Nlink != 1 {
		return nil, errors.New("CA lifecycle file has unsafe type, mode, or owner")
	}

	data, err := io.ReadAll(io.LimitReader(file, maxStateBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read CA lifecycle file: %w", err)
	}

	if len(data) > maxStateBytes {
		return nil, errors.New("CA lifecycle file exceeds size limit")
	}

	return data, nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)

	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary CA file: %w", err)
	}

	tempPath := temp.Name()

	removeTemp := true
	defer func() {
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()

	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set temporary CA file mode: %w", err)
	}

	if err := writeAll(temp, data); err != nil {
		closeErr := temp.Close()
		return errors.Join(fmt.Errorf("write temporary CA file: %w", err), closeErr)
	}

	if err := temp.Sync(); err != nil {
		closeErr := temp.Close()
		return errors.Join(fmt.Errorf("sync temporary CA file: %w", err), closeErr)
	}

	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary CA file: %w", err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("publish CA file: %w", err)
	}

	removeTemp = false

	return syncDirectory(dir)
}

func validateState(state diskState) error {
	if state.Version != diskVersion {
		return errors.New("unsupported CA state version")
	}

	if err := validateHostID(state.HostID); err != nil {
		return err
	}

	if state.ActiveStore == "" ||
		state.DesiredStore == "" ||
		state.Generation == 0 ||
		state.Fingerprint == "" ||
		len(state.PEM) == 0 {
		return errors.New("CA state is incomplete")
	}

	switch state.Phase {
	case phaseActive:
		if state.Reason != "" ||
			state.PreviousStore != "" ||
			state.PreviousGeneration != 0 {
			return errors.New("active CA state has pending work")
		}
	case phasePendingPublication:
		if state.Reason != reasonPendingPublication ||
			state.PreviousStore == "" ||
			state.PreviousGeneration == 0 {
			return errors.New("pending CA publication state is incomplete")
		}
	case phaseCleanup:
		if state.Reason != reasonCleanupPending {
			return errors.New("CA cleanup state is incomplete")
		}
	case phaseDegraded:
		if state.Reason == "" {
			return errors.New("degraded CA state has no reason")
		}
	default:
		return errors.New("CA state phase is invalid")
	}

	if (state.PreviousStore == "") != (state.PreviousGeneration == 0) {
		return errors.New("CA previous generation state is incomplete")
	}

	return nil
}

func validateJournal(journal transitionJournal) error {
	if journal.Version != diskVersion ||
		journal.Operation == "" ||
		journal.TargetStore == "" ||
		journal.TargetGeneration == 0 ||
		journal.Fingerprint == "" ||
		len(journal.PEM) == 0 {
		return errors.New("CA transition journal is incomplete")
	}

	switch journal.Operation {
	case operationProvision:
	case operationMigrate, operationRotate, operationCleanup:
		if journal.SourceStore == "" || journal.SourceGeneration == 0 {
			return errors.New("CA transition source is incomplete")
		}
	case operationRemove:
	default:
		return errors.New("CA transition operation is invalid")
	}

	return nil
}
