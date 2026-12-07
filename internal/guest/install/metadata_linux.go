package install

import (
	"archive/tar"
	"errors"
	"fmt"
	"os"
	"path"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

func makeDevice(root *os.Root, header *tar.Header) (result error) {
	if header.Devmajor < 0 || header.Devminor < 0 || header.Devmajor > 0xfff || header.Devminor > 0xfffff {
		return fmt.Errorf("invalid device numbers for %s", header.Name)
	}

	parent, err := root.OpenFile(path.Dir(header.Name), os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("open device parent: %w", err)
	}
	defer func() { result = errors.Join(result, parent.Close()) }()

	mode := uint32(unix.S_IFIFO | 0o600)

	switch header.Typeflag {
	case tar.TypeChar:
		mode = unix.S_IFCHR | 0o600
	case tar.TypeBlock:
		mode = unix.S_IFBLK | 0o600
	}

	device := unix.Mkdev(uint32(header.Devmajor), uint32(header.Devminor))
	//nolint:gosec // Validated Linux major/minor numbers fit in an int on supported 64-bit guests.
	if err := unix.Mknodat(int(parent.Fd()), path.Base(header.Name), mode, int(device)); err != nil {
		return fmt.Errorf("create device: %w", err)
	}

	return nil
}

func metadata(root *os.Root, header *tar.Header) (result error) {
	if header.Uid < 0 || header.Gid < 0 || uint64(header.Uid) >= 1<<32-1 || uint64(header.Gid) >= 1<<32-1 {
		return fmt.Errorf("invalid numeric ownership for %s", header.Name)
	}

	parent, err := root.OpenFile(path.Dir(header.Name), os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("open metadata parent: %w", err)
	}
	defer func() { result = errors.Join(result, parent.Close()) }()

	fd, name := int(parent.Fd()), path.Base(header.Name)
	if err := unix.Fchownat(fd, name, header.Uid, header.Gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("set ownership: %w", err)
	}

	if header.Typeflag != tar.TypeSymlink {
		if err := unix.Fchmodat(fd, name, uint32(header.Mode&0o7777), unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("set mode: %w", err)
		}
	}
	// Ownership changes clear set-ID and capabilities, so restore those only afterwards.
	for record, value := range header.PAXRecords {
		key, ok := strings.CutPrefix(record, "SCHILY.xattr.")
		if !ok {
			continue
		}

		if err := setXattrAt(fd, name, key, []byte(value)); err != nil {
			return fmt.Errorf("set xattr %s: %w", key, err)
		}
	}

	times := []unix.Timespec{
		{Sec: header.AccessTime.Unix(), Nsec: int64(header.AccessTime.Nanosecond())},
		{Sec: header.ModTime.Unix(), Nsec: int64(header.ModTime.Nanosecond())},
	}
	if header.AccessTime.IsZero() {
		times[0] = times[1]
	}

	if err := unix.UtimesNanoAt(fd, name, times, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("set timestamps: %w", err)
	}

	return nil
}

// setXattrAt uses the Linux 6.13 syscall, with a pinned-descriptor fallback for older hosts.
// A confined parent descriptor and NOFOLLOW preserve confinement for special files without opening devices.
func setXattrAt(fd int, name, key string, value []byte) error {
	pathname, err := unix.BytePtrFromString(name)
	if err != nil {
		return fmt.Errorf("xattr path: %w", err)
	}

	attribute, err := unix.BytePtrFromString(key)
	if err != nil {
		return fmt.Errorf("xattr name: %w", err)
	}

	if len(value) > 65536 {
		return errors.New("xattr value exceeds Linux size limit")
	}

	args := struct {
		Value uint64
		Size  uint32
		Flags uint32
	}{
		Value: uint64(uintptr(unsafe.Pointer(unsafe.SliceData(value)))),
		Size:  uint32(len(value)), //nolint:gosec // The Linux xattr size limit was checked above.
		Flags: 0,
	}
	_, _, errno := unix.Syscall6(
		unix.SYS_SETXATTRAT,
		uintptr(fd),
		uintptr(unsafe.Pointer(pathname)),
		unix.AT_SYMLINK_NOFOLLOW,
		uintptr(unsafe.Pointer(attribute)),
		uintptr(unsafe.Pointer(&args)),
		unsafe.Sizeof(args),
	)

	runtime.KeepAlive(value)

	if errno == unix.ENOSYS {
		return setXattrViaProc(fd, name, key, value)
	}

	if errno != 0 {
		return fmt.Errorf("setxattrat: %w", errno)
	}

	return nil
}

func setXattrViaProc(parent int, name, key string, value []byte) (result error) {
	fd, err := unix.Openat(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("pin xattr inode: %w", err)
	}
	defer func() { result = errors.Join(result, unix.Close(fd)) }()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return fmt.Errorf("stat xattr inode: %w", err)
	}
	// ext4 does not support symlink xattrs. Never let procfs dereference an image symlink.
	if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
		return fmt.Errorf("symlink xattrs: %w", unix.EOPNOTSUPP)
	}

	if err := unix.Setxattr(fmt.Sprintf("/proc/self/fd/%d", fd), key, value, 0); err != nil {
		return fmt.Errorf("set pinned inode xattr: %w", err)
	}

	return nil
}
