package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var releaseID = regexp.MustCompile("^[a-f0-9]{64}$")

func revision(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "release"))
	if err != nil {
		return "", fmt.Errorf("read guest revision: %w", err)
	}

	s := strings.TrimSpace(string(b))
	if !releaseID.MatchString(s) {
		return "", errors.New("invalid guest revision")
	}

	return s, nil
}

func copyBootAsset(assets, dest, name string) error {
	src, err := os.Open(filepath.Join(assets, name))
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = src.Close() }()

	out, err := os.OpenFile(filepath.Join(dest, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}

	_, writeErr := io.Copy(out, src)
	if err := errors.Join(writeErr, out.Close()); err != nil {
		return fmt.Errorf("copy %s: %w", name, err)
	}

	return nil
}

func installOS(dir, assets string) error {
	version, err := revision(assets)
	if err != nil {
		return err
	}

	tmp, err := os.MkdirTemp(dir, ".os-")
	if err != nil {
		return fmt.Errorf("prepare OS directory: %w", err)
	}

	defer func() { _ = os.RemoveAll(tmp) }()

	for _, name := range []string{"kernel", "initrd", "workload.initrd"} {
		if err := copyBootAsset(assets, tmp, name); err != nil {
			return err
		}
	}

	if err := expandDisk(filepath.Join(assets, "root.raw.gz"), filepath.Join(tmp, "root.raw")); err != nil {
		return err
	}
	// The pointer changes only after the complete new OS is available.
	next := filepath.Join(dir, "os-"+version[:12]+"-"+strings.TrimPrefix(filepath.Base(tmp), ".os-"))
	if err := os.Rename(tmp, next); err != nil {
		return fmt.Errorf("install OS files: %w", err)
	}

	if err := os.WriteFile(filepath.Join(next, "release"), []byte(version), 0o600); err != nil {
		return fmt.Errorf("record revision: %w", err)
	}

	link := filepath.Join(tmp, "selected")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return fmt.Errorf("prepare OS link: %w", err)
	}

	if err := os.Symlink(filepath.Base(next), link); err != nil {
		return fmt.Errorf("link OS slot: %w", err)
	}

	current := filepath.Join(dir, "os")

	old, _ := os.Readlink(current)
	if err := os.Rename(link, current); err != nil {
		return fmt.Errorf("select new OS: %w", err)
	}

	if old != "" && strings.HasPrefix(old, "os-") && filepath.Base(old) == old {
		if err := os.RemoveAll(filepath.Join(dir, old)); err != nil {
			return fmt.Errorf("reclaim old OS: %w", err)
		}
	}

	return nil
}

func (m *machine) upgrade(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.worker != nil {
		return errors.New("stop the host before upgrading")
	}

	dir := filepath.Join(m.paths.State, m.params.Name)
	if _, err := os.Stat(filepath.Join(dir, "data.raw")); err != nil {
		return fmt.Errorf("check persistent Docker disk: %w", err)
	}

	assets := filepath.Join(m.paths.Bin, "runtime")

	now, err := revision(filepath.Join(dir, "os"))
	if err != nil {
		return err
	}

	next, err := revision(assets)
	if err != nil {
		return err
	}

	if now == next {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("upgrade canceled: %w", err)
	}

	return installOS(dir, assets)
}

func auditTail(dir string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "audit.log"))
	if err != nil {
		return "", fmt.Errorf("open audit: %w", err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat audit: %w", err)
	}

	start := max(0, info.Size()-(64<<10))

	b, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return "", fmt.Errorf("read audit: %w", err)
	}

	return string(b), nil
}
