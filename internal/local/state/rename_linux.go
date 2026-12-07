package state

import (
	"os"

	"golang.org/x/sys/unix"
)

// RenameNoReplace moves a file or directory without replacing an existing destination.
func RenameNoReplace(oldpath, newpath string) error {
	return RenameNoReplaceAt(unix.AT_FDCWD, oldpath, unix.AT_FDCWD, newpath)
}

// RenameNoReplaceAt moves a file or directory relative to open directory descriptors without replacement.
func RenameNoReplaceAt(olddirfd int, oldpath string, newdirfd int, newpath string) error {
	if err := unix.Renameat2(olddirfd, oldpath, newdirfd, newpath, unix.RENAME_NOREPLACE); err != nil {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: err}
	}

	return nil
}
