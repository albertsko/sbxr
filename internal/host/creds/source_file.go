package creds

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type fileSource struct {
	path string
	uid  uint32
}

// NewFileSource returns a source that securely opens a mode-0600 regular file.
func NewFileSource(path string) (Source, error) {
	if !filepath.IsAbs(path) || strings.IndexByte(path, 0) >= 0 || filepath.Clean(path) == string(filepath.Separator) {
		return nil, errors.New("credential file path must be an absolute file path")
	}

	return &fileSource{
		path: filepath.Clean(path),
		uid:  uint32(os.Geteuid()), //nolint:gosec // Effective UIDs use the platform's unsigned 32-bit uid_t.
	}, nil
}

func (s *fileSource) Resolve(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, newFailure(codeTimeout)
	}

	file, failure := s.open()
	if failure != nil {
		return nil, failure
	}
	defer func() {
		_ = file.Close()
	}()

	value, err := io.ReadAll(io.LimitReader(file, defaultMaxValueBytes+1))
	if err != nil {
		return nil, newFailure(codeUnavailable)
	}

	if err := ctx.Err(); err != nil {
		clear(value)
		return nil, newFailure(codeTimeout)
	}

	if len(value) > defaultMaxValueBytes {
		clear(value)
		return nil, newFailure(codeInvalidValue)
	}

	value = trimOneLineEnding(value)

	return value, nil
}

func (s *fileSource) open() (*os.File, *Failure) {
	directoryFD, err := unix.Open(
		string(filepath.Separator),
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NONBLOCK,
		0,
	)
	if err != nil {
		return nil, newFailure(codeUnavailable)
	}

	components := strings.Split(strings.TrimPrefix(s.path, string(filepath.Separator)), string(filepath.Separator))
	for _, component := range components[:len(components)-1] {
		nextFD, failure := s.openDirectoryAt(directoryFD, component)
		_ = unix.Close(directoryFD)

		if failure != nil {
			return nil, failure
		}

		directoryFD = nextFD
	}

	fileFD, err := unix.Openat(
		directoryFD,
		components[len(components)-1],
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK,
		0,
	)
	_ = unix.Close(directoryFD)

	if err != nil {
		return nil, openFailure(err)
	}

	var stat unix.Stat_t
	if err := unix.Fstat(fileFD, &stat); err != nil {
		_ = unix.Close(fileFD)
		return nil, newFailure(codeUnavailable)
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Uid != s.uid ||
		stat.Mode&(unix.S_IRWXU|unix.S_IRWXG|unix.S_IRWXO|unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) !=
			unix.S_IRUSR|unix.S_IWUSR {
		_ = unix.Close(fileFD)
		return nil, newFailure(codeUnsafeFile)
	}

	return os.NewFile(uintptr(fileFD), s.path), nil
}

func (s *fileSource) openDirectoryAt(parentFD int, name string) (int, *Failure) {
	fd, err := unix.Openat(
		parentFD,
		name,
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_NONBLOCK,
		0,
	)
	if err != nil {
		return -1, openFailure(err)
	}

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, newFailure(codeUnavailable)
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFDIR ||
		stat.Uid != 0 && stat.Uid != s.uid ||
		stat.Mode&(unix.S_IWGRP|unix.S_IWOTH) != 0 {
		_ = unix.Close(fd)
		return -1, newFailure(codeUnsafeFile)
	}

	return fd, nil
}

func openFailure(err error) *Failure {
	switch {
	case errors.Is(err, unix.ENOENT):
		return newFailure(codeMissing)
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return newFailure(codeUnsafeFile)
	default:
		return newFailure(codeUnavailable)
	}
}
