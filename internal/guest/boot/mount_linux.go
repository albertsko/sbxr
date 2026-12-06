package boot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func confinedOpen(root *os.Root, name string, flags, mode uint64) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open directory anchor: %w", err)
	}
	defer closeReadOnly(dir)

	fd, err := unix.Openat2(int(dir.Fd()), name, &unix.OpenHow{
		Flags:   flags | unix.O_CLOEXEC,
		Mode:    mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, fmt.Errorf("open confined %s: %w", name, err)
	}

	return os.NewFile(uintptr(fd), name), nil
}

func mountTarget(root *os.Root, name string) (*os.File, error) {
	return typedTarget(root, name, true)
}

func regularTarget(root *os.Root, name string) (*os.File, error) {
	return typedTarget(root, name, false)
}

func typedTarget(root *os.Root, name string, directory bool) (*os.File, error) {
	f, err := confinedOpen(root, name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat target %s: %w", name, err)
	}

	if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		_ = f.Close()
		return nil, fmt.Errorf("unsafe mount target type: %s (%s)", name, info.Mode())
	}

	return f, nil
}

func fdPath(f *os.File) string {
	return fmt.Sprintf("/proc/self/fd/%d", f.Fd())
}

func prepareLayout(root *os.Root) error {
	if err := layoutVersion(root); err != nil {
		return err
	}

	for _, name := range []string{
		"etc", "etc/upper", "etc/work", "var", "var/upper", "var/work",
		"docker", "containerd",
	} {
		if err := layoutDirectory(root, name); err != nil {
			return err
		}
	}

	return nil
}

func layoutVersion(root *os.Root) error {
	entry, err := confinedOpen(root, "layout", unix.O_PATH|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return createLayoutVersion(root)
	}

	if err != nil {
		return err
	}

	defer closeReadOnly(entry)

	info, err := entry.Stat()
	if err != nil {
		return fmt.Errorf("stat layout: %w", err)
	}

	if !info.Mode().IsRegular() {
		return errors.New("layout is not a regular file")
	}

	f, err := os.Open(fdPath(entry))
	if err != nil {
		return fmt.Errorf("open pinned layout: %w", err)
	}
	defer closeReadOnly(f)

	version, err := io.ReadAll(io.LimitReader(f, 17))
	if err != nil {
		return fmt.Errorf("read layout: %w", err)
	}

	if len(version) > 16 || strings.TrimRight(string(version), "\n") != "1" {
		return fmt.Errorf("unsupported data layout %q", version)
	}

	return nil
}

func createLayoutVersion(root *os.Root) error {
	f, err := confinedOpen(root, "layout", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return err
	}

	_, writeErr := f.WriteString("1\n")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("write layout: %w", err)
	}

	return nil
}

func layoutDirectory(root *os.Root, name string) error {
	parent, leaf, found := strings.Cut(name, "/")
	if !found {
		parent, leaf = ".", name
	}

	dir, err := mountTarget(root, parent)
	if err != nil {
		return err
	}
	defer closeReadOnly(dir)

	err = unix.Mkdirat(int(dir.Fd()), leaf, 0o755)
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("create layout directory %s: %w", name, err)
	}

	f, err := mountTarget(root, name)
	if err != nil {
		return err
	}

	closeReadOnly(f)

	return nil
}

func mountAt(source, target, kind string, flags uintptr, options string) error {
	if err := unix.Mount(source, target, kind, flags, options); err != nil {
		return fmt.Errorf("mount %s on %s: %w", source, target, err)
	}

	return nil
}

func mountDirectory(root *os.Root, name, source, kind string, flags uintptr, options string) error {
	target, err := mountTarget(root, name)
	if err != nil {
		return err
	}
	defer closeReadOnly(target)

	return mountAt(source, fdPath(target), kind, flags, options)
}

func mountOverlay(root, data *os.Root, name string) error {
	lower, err := mountTarget(root, name)
	if err != nil {
		return err
	}
	defer closeReadOnly(lower)

	upper, err := mountTarget(data, name+"/upper")
	if err != nil {
		return err
	}
	defer closeReadOnly(upper)

	work, err := mountTarget(data, name+"/work")
	if err != nil {
		return err
	}
	defer closeReadOnly(work)

	options := "lowerdir=" + fdPath(lower) + ",upperdir=" + fdPath(upper) + ",workdir=" + fdPath(work) +
		",index=off,metacopy=off,xino=off,redirect_dir=nofollow"

	return mountAt("overlay", fdPath(lower), "overlay", 0, options)
}

func mountStore(root, data *os.Root, name string) error {
	source, err := mountTarget(data, name)
	if err != nil {
		return err
	}
	defer closeReadOnly(source)

	return mountDirectory(root, "var/lib/"+name, fdPath(source), "", unix.MS_BIND, "")
}

func bindRuntimeFile(root *os.Root, name string) error {
	target, err := regularTarget(root, "etc/"+name)
	if err != nil {
		return err
	}
	defer closeReadOnly(target)

	return mountAt("/sysroot/run/sbxr/"+name, fdPath(target), "", unix.MS_BIND, "")
}

func closeReadOnly(file io.Closer) {
	_ = file.Close() // These handles have no pending writes.
}
