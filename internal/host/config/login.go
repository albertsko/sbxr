package config

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const loginLabel = "com.github.albertsko.sbxr.login"

// CheckLogin compares the next-login job with the currently applied settings.
func (s Store) CheckLogin(enabled bool) error {
	if s.loginPath == "" {
		if enabled {
			return errors.New("login activation is unavailable on this host")
		}

		return nil
	}

	want, err := s.loginJob(enabled)
	if err != nil {
		return err
	}

	if filepath.Base(s.loginPath) == loginUnit {
		target, err := loginTarget(s.loginPath)
		if err != nil {
			return err
		}

		if target != wantedTarget(enabled) {
			return errors.New("systemd login link differs from applied settings")
		}
	}

	got, err := os.ReadFile(s.loginPath)
	if !enabled && errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read login registration: %w", err)
	}

	if !enabled || !bytes.Equal(got, want) {
		return errors.New("login registration differs from applied settings")
	}

	return nil
}

// Serialize the first and last autostart changes across different VM locks.
func (s Store) withLogin(name string, enabled bool, commit func() error) (err error) {
	if s.loginPath == "" {
		return commit()
	}

	dir, err := os.Open(s.Dir(""))
	if err != nil {
		return fmt.Errorf("open VM directory: %w", err)
	}
	defer func() { err = errors.Join(err, dir.Close()) }()

	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock login registration: %w", err)
	}

	if !enabled {
		enabled, err = s.otherAutostart(name)
		if err != nil {
			return err
		}
	}

	next, err := s.loginJob(enabled)
	if err != nil {
		return err
	}

	if filepath.Base(s.loginPath) == loginUnit {
		return updateLogin(s.loginPath, next, func() error {
			return updateLoginLink(s.loginPath, enabled, commit)
		})
	}

	return updateLogin(s.loginPath, next, commit)
}

func (s Store) otherAutostart(name string) (bool, error) {
	names, err := s.List()
	if err != nil {
		return false, err
	}

	for _, other := range names {
		if other == name {
			continue
		}

		_, settings, err := s.Load(other)
		if err != nil {
			return false, fmt.Errorf("check autostart for %q: %w", other, err)
		}

		if settings.Autostart {
			return true, nil
		}
	}

	return false, nil
}

func updateLogin(path string, next []byte, commit func() error) error {
	previous, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read login registration: %w", err)
	}

	if (previous == nil) == (next == nil) && bytes.Equal(previous, next) {
		return commit()
	}

	if err := writeLogin(path, next); err != nil {
		return fmt.Errorf("update login registration: %w", err)
	}

	if err := commit(); err != nil {
		return errors.Join(err, writeLogin(path, previous))
	}

	return nil
}

func writeLogin(path string, data []byte) error {
	if data == nil {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove login registration: %w", err)
		}

		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create login directory: %w", err)
	}

	return write(path, data)
}

func (s Store) loginJob(enabled bool) ([]byte, error) {
	if !enabled {
		return nil, nil
	}

	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve login executable: %w", err)
	}

	if filepath.Base(s.loginPath) == loginUnit {
		return s.systemdUnit(systemdExecutable(executable, os.Args)), nil
	}

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>_owner</string>
    <string>--login</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>XDG_CONFIG_HOME</key><string>%s</string>
    <key>XDG_STATE_HOME</key><string>%s</string>
    <key>XDG_CACHE_HOME</key><string>%s</string>
  </dict>
  <key>RunAtLoad</key><true/>
</dict>
</plist>
`, loginLabel, html.EscapeString(executable), html.EscapeString(filepath.Dir(s.Config)),
		html.EscapeString(filepath.Dir(s.State)), html.EscapeString(filepath.Dir(s.Cache)))

	return []byte(plist), nil
}
