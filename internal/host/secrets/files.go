package secrets

import (
	"crypto/rand"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// openDirectory checks the descriptor, including when an existing path is supplied.
func openDirectory(path string) (*os.File, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, errStorage
	}

	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errStorage
	}

	file := os.NewFile(uintptr(fd), path)
	if err := checkFile(file, true); err != nil {
		_ = file.Close()
		return nil, err
	}

	return file, nil
}

func checkFile(file *os.File, directory bool) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return errStorage
	}

	if int64(stat.Uid) != int64(os.Getuid()) {
		return errStorage
	}

	if directory {
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR || stat.Mode&0o7777 != 0o700 {
			return errStorage
		}

		return nil
	}

	// An atomically replaced file can lose its final link while a reader holds the old descriptor.
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o7777 != 0o600 || stat.Nlink > 1 {
		return errStorage
	}

	return nil
}

func openPrivate(directory *os.File, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(directory.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if errors.Is(err, unix.ENOENT) {
		return nil, errMissing
	}

	if err != nil {
		return nil, errStorage
	}

	file := os.NewFile(uintptr(fd), name)
	if err := checkFile(file, false); err != nil {
		_ = file.Close()

		if flags&unix.O_CREAT != 0 && flags&unix.O_EXCL != 0 {
			_ = unix.Unlinkat(int(directory.Fd()), name, 0)
		}

		return nil, err
	}

	return file, nil
}

func readPrivate(directory *os.File, name string, limit int64) ([]byte, error) {
	file, err := openPrivate(directory, name, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	value, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(value)) > limit {
		return nil, errStorage
	}

	return value, nil
}

func checkTarget(directory *os.File, name string) error {
	file, err := openPrivate(directory, name, unix.O_RDONLY)
	if errors.Is(err, errMissing) {
		return nil
	}

	if err != nil {
		return err
	}

	if err := file.Close(); err != nil {
		return errStorage
	}

	return nil
}

func writePrivate(directory *os.File, name string, value []byte) error {
	if err := checkTarget(directory, name); err != nil {
		return err
	}

	temporary := ".tmp-" + rand.Text()

	file, err := openPrivate(directory, temporary, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return err
	}

	defer func() { _ = file.Close(); _ = unix.Unlinkat(int(directory.Fd()), temporary, 0) }()

	if _, err := file.Write(value); err != nil {
		return errStorage
	}

	if err := file.Sync(); err != nil {
		return errStorage
	}

	if err := file.Close(); err != nil {
		return errStorage
	}

	if err := checkTarget(directory, name); err != nil {
		return err
	}

	if err := unix.Renameat(int(directory.Fd()), temporary, int(directory.Fd()), name); err != nil {
		return errStorage
	}

	if err := directory.Sync(); err != nil {
		return errStorage
	}

	return nil
}
