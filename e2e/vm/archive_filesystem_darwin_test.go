package vm_test

import (
	"testing"

	"golang.org/x/sys/unix"
)

func archiveFilesystemName(t *testing.T, path string) string {
	t.Helper()

	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		t.Fatal(err)
	}

	return unix.ByteSliceToString(stat.Fstypename[:])
}
