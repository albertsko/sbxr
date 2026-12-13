package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
)

const (
	applied  = "applied.yaml"
	metadata = "metadata.json"
)

func Open() (Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Store{}, fmt.Errorf("resolve home directory: %w", err)
	}

	root := func(key, fallback string) string {
		path := os.Getenv(key)
		if !filepath.IsAbs(path) {
			path = filepath.Join(home, fallback)
		}

		return filepath.Join(path, "sbxr")
	}

	config := root("XDG_CONFIG_HOME", ".config")

	var loginPath string

	switch runtime.GOOS {
	case "darwin":
		loginPath = filepath.Join(home, "Library", "LaunchAgents", loginLabel+".plist")
	case "linux":
		loginPath = filepath.Join(filepath.Dir(config), "systemd", "user", loginUnit)
	}

	return Store{
		Config:    config,
		State:     root("XDG_STATE_HOME", ".local/state"),
		Cache:     root("XDG_CACHE_HOME", ".cache"),
		loginPath: loginPath,
	}, nil
}

func (s Store) Dir(name string) string {
	return filepath.Join(s.State, "vms", name)
}

func (s Store) Path(name string) string {
	return filepath.Join(s.Config, "vms", name+".yaml")
}

func (s Store) List() ([]string, error) {
	names := []string{}

	entries, err := os.ReadDir(s.Dir(""))
	if errors.Is(err, fs.ErrNotExist) {
		return names, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list VMs: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() && ValidateName(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}

	return names, nil
}

func (s Store) Current() (string, error) {
	data, err := os.ReadFile(filepath.Join(s.State, "current"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read VM selection: %w", err)
	}

	name := strings.TrimSuffix(string(data), "\n")

	return name, ValidateName(name)
}

func (s Store) Resolve(name string) (string, error) {
	if name != "" {
		return name, s.installed(name)
	}

	selected, err := s.Current()
	if err != nil {
		return "", err
	}

	if selected != "" {
		return selected, s.installed(selected)
	}

	names, err := s.List()
	if err != nil {
		return "", err
	}

	switch len(names) {
	case 0:
		return "", errors.New("no installed VMs: run sbxr add NAME")
	case 1:
		return names[0], nil
	default:
		return "", errors.New("multiple VMs: run sbxr use NAME or specify a name")
	}
}

func (s Store) installed(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}

	info, err := os.Lstat(s.Dir(name))
	if err != nil {
		return fmt.Errorf("cannot find VM %q: %w", name, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("invalid VM directory for %q", name)
	}

	return nil
}

func (s Store) Use(name string) error {
	if err := s.installed(name); err != nil {
		return err
	}

	return write(filepath.Join(s.State, "current"), []byte(name+"\n"))
}

func write(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".settings-")
	if err != nil {
		return fmt.Errorf("prepare %s: %w", path, err)
	}

	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, errors.Join(err, os.Remove(f.Name())))
	}

	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, errors.Join(err, os.Remove(f.Name())))
	}

	return nil
}

func (s Store) Create(meta Metadata, settings Settings, install func(dir string) error) error {
	if err := ValidateName(meta.Name); err != nil {
		return err
	}

	if err := s.installed(meta.Name); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("VM %q already exists or is inaccessible", meta.Name)
	}

	if meta.Disk == "" {
		meta.Disk = DefaultDisk
	}

	size, err := ParseSize(meta.Disk)
	if err != nil {
		return fmt.Errorf("disk: %w", err)
	}

	meta.Disk = formatSize(size)

	data, err := encode(settings)
	if err != nil {
		return err
	}

	dir, err := s.stage(meta, data, install)
	if err != nil {
		return err
	}

	publish := func() error {
		if !settings.Autostart {
			return s.publish(meta.Name, dir, data)
		}

		return s.withLogin(meta.Name, true, func() error { return s.publish(meta.Name, dir, data) })
	}

	if err := publish(); err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}

	return nil
}

func (s Store) publish(name, dir string, data []byte) error {
	path := s.Path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create settings: %w", err)
	}

	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}

	if err := os.Rename(dir, s.Dir(name)); err != nil {
		return errors.Join(err, os.Remove(path))
	}

	return nil
}

func (s Store) stage(meta Metadata, data []byte, install func(string) error) (string, error) {
	if err := os.MkdirAll(s.Dir(""), 0o700); err != nil {
		return "", fmt.Errorf("create state directory: %w", err)
	}

	dir, err := os.MkdirTemp(s.Dir(""), ".install-")
	if err != nil {
		return "", fmt.Errorf("stage VM: %w", err)
	}

	if install != nil {
		if err := install(dir); err != nil {
			return "", errors.Join(err, os.RemoveAll(dir))
		}
	}

	raw, err := json.Marshal(meta)
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	if err := write(filepath.Join(dir, metadata), raw); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	if err := write(filepath.Join(dir, applied), data); err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	return dir, nil
}

func (s Store) Load(name string) (Metadata, Settings, error) {
	meta, data, err := s.loadApplied(name)
	if err != nil {
		return Metadata{}, Settings{}, err
	}

	settings, err := decode(data)

	return meta, settings, err
}

func (s Store) loadApplied(name string) (Metadata, []byte, error) {
	if err := s.installed(name); err != nil {
		return Metadata{}, nil, err
	}

	raw, err := os.ReadFile(filepath.Join(s.Dir(name), metadata))
	if err != nil {
		return Metadata{}, nil, fmt.Errorf("read metadata: %w", err)
	}

	var meta Metadata
	if err := json.Unmarshal(raw, &meta); err != nil {
		return Metadata{}, nil, fmt.Errorf("decode metadata: %w", err)
	}

	if meta.Name != name {
		return Metadata{}, nil, fmt.Errorf("metadata does not match VM %q", name)
	}

	data, err := os.ReadFile(filepath.Join(s.Dir(name), applied))
	if err != nil {
		return Metadata{}, nil, fmt.Errorf("read applied settings: %w", err)
	}

	return meta, data, nil
}

func (s Store) Pending(name string) (bool, error) {
	if err := s.installed(name); err != nil {
		return false, err
	}

	current, err := os.ReadFile(filepath.Join(s.Dir(name), applied))
	if err != nil {
		return false, fmt.Errorf("read applied settings: %w", err)
	}

	return s.desiredChanged(name, current)
}

func (s Store) desiredChanged(name string, current []byte) (bool, error) {
	desired, err := os.ReadFile(s.Path(name))
	if err != nil {
		return false, fmt.Errorf("read desired settings: %w", err)
	}

	return !bytes.Equal(current, desired), nil
}

// Save replaces all settings. Use Edit for partial changes.
func (s Store) Save(name string, settings Settings) error {
	return s.Edit(name, func(current *Settings) { *current = settings })
}

// Edit applies changes to the latest settings while holding the VM lock.
func (s Store) Edit(name string, edits ...func(*Settings)) (err error) {
	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	_, previous, err := s.loadApplied(name)
	if err != nil {
		return err
	}

	settings, err := decode(previous)
	if err != nil {
		return err
	}

	pending, err := s.desiredChanged(name, previous)
	if err != nil {
		return err
	}

	if pending {
		return errors.New("pending YAML edits: run sbxr config --apply first")
	}

	for _, edit := range edits {
		edit(&settings)
	}

	return s.commit(name, settings, previous)
}

func (s Store) writeDesired(name string, previous, data []byte) error {
	changed, err := s.desiredChanged(name, previous)
	if err != nil {
		return err
	}

	if changed {
		return errors.New("YAML changed during edit: review pending settings and retry")
	}

	return write(s.Path(name), data)
}

func (s Store) commit(name string, settings Settings, previous []byte) error {
	data, err := encode(settings)
	if err != nil {
		return err
	}

	return s.withLogin(name, settings.Autostart, func() error {
		if err := s.writeDesired(name, previous, data); err != nil {
			return err
		}

		if err := write(filepath.Join(s.Dir(name), applied), data); err != nil {
			return errors.Join(err, s.writeDesired(name, data, previous))
		}

		return nil
	})
}

func (s Store) Apply(name string) (err error) {
	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	_, previous, err := s.Load(name)
	if err != nil {
		return err
	}

	raw, err := os.ReadFile(s.Path(name))
	if err != nil {
		return fmt.Errorf("read desired settings: %w", err)
	}

	settings, err := decode(raw)
	if err != nil {
		return err
	}

	if !reflect.DeepEqual(previous.Credentials, settings.Credentials) {
		return errors.New("unapproved credential changes: use sbxr cred")
	}

	return s.commit(name, settings, raw)
}

func (s Store) Remove(name string) (err error) {
	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	return s.withLogin(name, false, func() error { return s.remove(name) })
}

func (s Store) remove(name string) error {
	selected, err := s.Current()
	if err != nil {
		return err
	}

	if selected == name {
		if err := os.Remove(filepath.Join(s.State, "current")); err != nil {
			return fmt.Errorf("clear selection: %w", err)
		}
	}

	if err := os.Remove(s.Path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove settings: %w", err)
	}

	if err := os.RemoveAll(s.Dir(name)); err != nil {
		return fmt.Errorf("remove VM: %w", err)
	}

	return nil
}
