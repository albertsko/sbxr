package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
)

const maxSymlinkHops = 40

var writeLocks sync.Map

// ErrConcurrentChange means a config path, target identity, or content changed after it was read.
var ErrConcurrentChange = errors.New("config changed since it was read")

type fileIdentity struct {
	Path string
	Dev  string
	Ino  uint64
	UID  uint32
	Mode uint32
}

type pathState struct {
	logical    string
	resolved   string
	identities []fileIdentity
	exists     bool
}

type fileSnapshot struct {
	state  pathState
	digest [sha256.Size]byte
}

func readConfigFile(path string) ([]byte, *fileSnapshot, error) {
	state, err := inspectConfigPath(path, false)
	if err != nil {
		return nil, nil, err
	}

	parent, err := os.OpenRoot(filepath.Dir(state.resolved))
	if err != nil {
		return nil, nil, fmt.Errorf("open config parent %s: %w", filepath.Dir(state.resolved), err)
	}
	defer closeRoot(parent)

	file, err := parent.Open(filepath.Base(state.resolved))
	if err != nil {
		return nil, nil, fmt.Errorf("open config file %s: %w", path, err)
	}
	defer closeFile(file)

	info, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("inspect open config file %s: %w", path, err)
	}

	openIdentity, err := identity(state.resolved, info)
	if err != nil {
		return nil, nil, err
	}

	if !sameFileIdentity(state.identities[len(state.identities)-1], openIdentity) {
		return nil, nil, fmt.Errorf("%w: target identity changed while opening %s", ErrConcurrentChange, path)
	}

	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read config file %s: %w", path, err)
	}

	if len(data) > maxConfigBytes {
		return nil, nil, fmt.Errorf("config file %s exceeds the %d-byte limit", path, maxConfigBytes)
	}

	return data, &fileSnapshot{state: *state, digest: sha256.Sum256(data)}, nil
}

func writeConfigFile(path string, expected *fileSnapshot, previous, next []byte) error {
	lockValue, _ := writeLocks.LoadOrStore(path, &sync.Mutex{})

	lock, ok := lockValue.(*sync.Mutex)
	if !ok {
		return errors.New("config write lock has an unexpected type")
	}

	lock.Lock()
	defer lock.Unlock()

	state, err := verifySnapshot(path, expected)
	if err != nil {
		return err
	}

	parent, err := os.OpenRoot(filepath.Dir(state.resolved))
	if err != nil {
		return fmt.Errorf("open config target parent %s: %w", filepath.Dir(state.resolved), err)
	}
	defer closeRoot(parent)

	targetName := filepath.Base(state.resolved)

	tempName, err := stageFile(parent, "."+targetName+".tmp-", next)
	if err != nil {
		return err
	}

	defer func() {
		_ = parent.Remove(tempName)
	}()

	if state.exists {
		if err := replaceBackup(parent, targetName, previous); err != nil {
			return err
		}
	}

	if _, err := verifySnapshot(path, expected); err != nil {
		return err
	}

	if err := parent.Rename(tempName, targetName); err != nil {
		return fmt.Errorf("replace config target %s: %w", state.resolved, err)
	}

	if err := syncRoot(parent); err != nil {
		return fmt.Errorf("sync config directory %s: %w", filepath.Dir(state.resolved), err)
	}

	return nil
}

func verifySnapshot(path string, expected *fileSnapshot) (*pathState, error) {
	state, err := inspectConfigPath(path, expected == nil || !expected.state.exists)
	if err != nil {
		return nil, err
	}

	if expected == nil || !expected.state.exists {
		if state.exists {
			return nil, fmt.Errorf("%w: %s was created", ErrConcurrentChange, path)
		}

		return state, nil
	}

	if !state.exists || state.resolved != expected.state.resolved ||
		!slices.Equal(state.identities, expected.state.identities) {
		return nil, fmt.Errorf(
			"%w: path or target identity changed for %s (%s)",
			ErrConcurrentChange,
			path,
			identityDifference(expected.state, *state),
		)
	}

	_, current, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}

	if current.digest != expected.digest {
		return nil, fmt.Errorf("%w: content changed for %s", ErrConcurrentChange, path)
	}

	return state, nil
}

func identityDifference(expected, current pathState) string {
	if expected.resolved != current.resolved {
		return fmt.Sprintf("resolved target was %s, now %s", expected.resolved, current.resolved)
	}

	if len(expected.identities) != len(current.identities) {
		return fmt.Sprintf("path component count was %d, now %d", len(expected.identities), len(current.identities))
	}

	for index := range expected.identities {
		if expected.identities[index] != current.identities[index] {
			return fmt.Sprintf(
				"path component was %#v, now %#v",
				expected.identities[index],
				current.identities[index],
			)
		}
	}

	return "target existence changed"
}

//nolint:gocognit // Keeping validation and symlink traversal together makes the security checks auditable.
func inspectConfigPath(path string, allowMissing bool) (*pathState, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("config path must be absolute: %q", path)
	}

	root, err := os.OpenRoot(string(filepath.Separator))
	if err != nil {
		return nil, fmt.Errorf("open filesystem root: %w", err)
	}
	defer closeRoot(root)

	pending := splitAbsolute(path)
	resolved := make([]string, 0, len(pending))
	identities := make([]fileIdentity, 0, len(pending)+1)
	hops := 0

	rootInfo, err := root.Lstat(".")
	if err != nil {
		return nil, fmt.Errorf("inspect filesystem root: %w", err)
	}

	if err := validateDirectory(string(filepath.Separator), rootInfo); err != nil {
		return nil, err
	}

	rootIdentity, err := identity(string(filepath.Separator), rootInfo)
	if err != nil {
		return nil, err
	}

	identities = append(identities, rootIdentity)

	for len(pending) > 0 {
		component := pending[0]
		pending = pending[1:]
		relative := filepath.Join(append(slices.Clone(resolved), component)...)
		absolute := string(filepath.Separator) + relative

		info, err := root.Lstat(relative)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && allowMissing && len(pending) == 0 {
				return &pathState{
					logical:    path,
					resolved:   absolute,
					identities: identities,
					exists:     false,
				}, nil
			}

			return nil, fmt.Errorf("inspect config path %s: %w", absolute, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return nil, fmt.Errorf("config path %s has more than %d symlink hops", path, maxSymlinkHops)
			}

			if err := validateSymlink(absolute, info); err != nil {
				return nil, err
			}

			linkIdentity, err := identity(absolute, info)
			if err != nil {
				return nil, err
			}

			identities = append(identities, linkIdentity)

			target, err := root.Readlink(relative)
			if err != nil {
				return nil, fmt.Errorf("read config symlink %s: %w", absolute, err)
			}

			var targetPath string
			if filepath.IsAbs(target) {
				targetPath = filepath.Clean(target)
			} else {
				targetPath = filepath.Clean(
					filepath.Join(string(filepath.Separator), filepath.Join(resolved...), target),
				)
			}

			pending = append(splitAbsolute(targetPath), pending...)
			resolved = resolved[:0]

			continue
		}

		resolved = append(resolved, component)

		if len(pending) > 0 {
			if err := validateDirectory(absolute, info); err != nil {
				return nil, err
			}

			componentIdentity, err := identity(absolute, info)
			if err != nil {
				return nil, err
			}

			identities = append(identities, componentIdentity)

			continue
		}

		if err := validateTarget(absolute, info); err != nil {
			return nil, err
		}

		targetIdentity, err := identity(absolute, info)
		if err != nil {
			return nil, err
		}

		identities = append(identities, targetIdentity)

		return &pathState{
			logical:    path,
			resolved:   absolute,
			identities: identities,
			exists:     true,
		}, nil
	}

	return nil, fmt.Errorf("config path %q does not name a file", path)
}

func validateDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() {
		return fmt.Errorf("config parent %s must be a directory", path)
	}

	uid, err := fileUID(info)
	if err != nil {
		return fmt.Errorf("inspect config parent %s owner: %w", path, err)
	}

	if uid != 0 && int64(uid) != int64(os.Getuid()) {
		return fmt.Errorf(
			"config parent %s is owned by uid %d; move it under a directory owned by root or uid %d",
			path,
			uid,
			os.Getuid(),
		)
	}

	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf(
			"config parent %s has unsafe mode %04o; remove group and other write permissions",
			path,
			info.Mode().Perm(),
		)
	}

	return nil
}

func validateSymlink(path string, info os.FileInfo) error {
	uid, err := fileUID(info)
	if err != nil {
		return fmt.Errorf("inspect config symlink %s owner: %w", path, err)
	}

	if uid != 0 && int64(uid) != int64(os.Getuid()) {
		return fmt.Errorf(
			"config symlink %s is owned by uid %d; change its owner to root or uid %d",
			path,
			uid,
			os.Getuid(),
		)
	}

	return nil
}

func validateTarget(path string, info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config target %s must be a regular file", path)
	}

	uid, err := fileUID(info)
	if err != nil {
		return fmt.Errorf("inspect config target %s owner: %w", path, err)
	}

	if int64(uid) != int64(os.Getuid()) {
		return fmt.Errorf("config target %s is owned by uid %d; change its owner to uid %d", path, uid, os.Getuid())
	}

	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("config target %s has unsafe mode %04o; run chmod go-w %q", path, info.Mode().Perm(), path)
	}

	return nil
}

func fileUID(info os.FileInfo) (uint32, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("unsupported file information")
	}

	return stat.Uid, nil
}

func identity(path string, info os.FileInfo) (fileIdentity, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdentity{}, fmt.Errorf("inspect %s identity: unsupported file information", path)
	}

	return fileIdentity{
		Path: path,
		Dev:  fmt.Sprint(stat.Dev),
		Ino:  stat.Ino,
		UID:  stat.Uid,
		Mode: uint32(info.Mode()),
	}, nil
}

func sameFileIdentity(left, right fileIdentity) bool {
	return left.Dev == right.Dev && left.Ino == right.Ino && left.UID == right.UID &&
		left.Mode == right.Mode
}

func splitAbsolute(path string) []string {
	cleaned := filepath.Clean(path)
	volume := filepath.VolumeName(cleaned)

	trimmed := strings.TrimPrefix(cleaned, volume+string(filepath.Separator))
	if trimmed == "" || trimmed == "." {
		return nil
	}

	return strings.Split(trimmed, string(filepath.Separator))
}

func stageFile(root *os.Root, prefix string, data []byte) (string, error) {
	name, err := randomName(prefix)
	if err != nil {
		return "", err
	}

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create staged config file %s: %w", name, err)
	}

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = root.Remove(name)

		return "", fmt.Errorf("write staged config file %s: %w", name, err)
	}

	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = root.Remove(name)

		return "", fmt.Errorf("sync staged config file %s: %w", name, err)
	}

	if err := file.Close(); err != nil {
		_ = root.Remove(name)

		return "", fmt.Errorf("close staged config file %s: %w", name, err)
	}

	return name, nil
}

func replaceBackup(root *os.Root, targetName string, previous []byte) error {
	backupName := targetName + ".bak"

	info, err := root.Lstat(backupName)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("config backup %s must be a regular file, not a symlink", backupName)
		}

		if err := validateTarget(backupName, info); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect config backup %s: %w", backupName, err)
	}

	tempName, err := stageFile(root, "."+backupName+".tmp-", previous)
	if err != nil {
		return err
	}
	defer func() {
		_ = root.Remove(tempName)
	}()

	if err := root.Rename(tempName, backupName); err != nil {
		return fmt.Errorf("replace config backup %s: %w", backupName, err)
	}

	return syncRoot(root)
}

func randomName(prefix string) (string, error) {
	var suffix [12]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("generate staged config name: %w", err)
	}

	return prefix + hex.EncodeToString(suffix[:]), nil
}

func syncRoot(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}

	syncErr := directory.Sync()
	closeErr := directory.Close()

	if syncErr != nil {
		syncErr = fmt.Errorf("sync directory: %w", syncErr)
	}

	if closeErr != nil {
		closeErr = fmt.Errorf("close directory after sync: %w", closeErr)
	}

	return errors.Join(syncErr, closeErr)
}

func closeRoot(root *os.Root) {
	_ = root.Close()
}

func closeFile(file *os.File) {
	_ = file.Close()
}
