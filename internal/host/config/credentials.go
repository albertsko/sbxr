package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const approvals = "credentials.json"

func approvalData(name string, grants []Credential) ([]byte, error) {
	data, err := json.Marshal(struct {
		Name   string
		Grants []Credential
	}{Name: name, Grants: grants})
	if err != nil {
		return nil, fmt.Errorf("encode credential approvals: %w", err)
	}

	return data, nil
}

// ApprovedCredentials reads only applied settings, never the editable YAML.
func (s Store) ApprovedCredentials(name string) ([]Credential, error) {
	_, settings, err := s.Load(name)
	if err != nil {
		return nil, err
	}

	if err := s.checkApprovals(name, settings.Credentials); err != nil {
		return nil, err
	}

	return settings.Credentials, nil
}

func (s Store) checkApprovals(name string, grants []Credential) error {
	if len(grants) == 0 {
		return nil
	}

	want, err := approvalData(name, grants)
	if err != nil {
		return err
	}

	data, err := os.ReadFile(filepath.Join(s.Dir(name), approvals))
	if err != nil {
		return fmt.Errorf("read credential approvals: %w", err)
	}

	if !bytes.Equal(data, want) {
		return errors.New("applied credentials do not match local approvals")
	}

	return nil
}

// EditCredential adds a grant or removes the grant for its host.
func (s Store) EditCredential(name string, grant Credential, remove bool) (err error) {
	lock, err := s.Lock(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()

	pending, err := s.Pending(name)
	if err != nil {
		return err
	}

	if pending {
		return errors.New("pending YAML edits: run sbxr config --apply first")
	}

	_, settings, err := s.Load(name)
	if err != nil {
		return err
	}

	grants := settings.Credentials
	if err := s.checkApprovals(name, grants); err != nil {
		return err
	}

	i, found := slices.BinarySearchFunc(grants, grant.Host, func(c Credential, host string) int {
		return strings.Compare(c.Host, host)
	})

	switch {
	case remove && !found:
		return errors.New("no credential for this host")
	case remove:
		settings.Credentials = slices.Delete(grants, i, i+1)
	case found:
		return errors.New("credential already exists: use sbxr cred rm first")
	default:
		settings.Credentials = slices.Insert(grants, i, grant)
	}

	return s.commitCredentials(name, settings)
}

func (s Store) commitCredentials(name string, settings Settings) error {
	next, err := encode(settings)
	if err != nil {
		return err
	}

	data, err := approvalData(name, settings.Credentials)
	if err != nil {
		return err
	}

	path := filepath.Join(s.Dir(name), approvals)

	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read previous approvals: %w", err)
	}

	appliedPath := filepath.Join(s.Dir(name), applied)

	previous, err := os.ReadFile(appliedPath)
	if err != nil {
		return fmt.Errorf("read previous settings: %w", err)
	}

	if err := s.writeDesired(name, previous, next); err != nil {
		return err
	}

	if err := write(path, data); err != nil {
		return errors.Join(err, s.writeDesired(name, next, previous))
	}

	// Publish applied settings last. A mismatched approval fails closed.
	if err := write(appliedPath, next); err != nil {
		restore := func() error {
			if old == nil {
				return os.Remove(path)
			}

			return write(path, old)
		}

		return errors.Join(err, restore(), s.writeDesired(name, next, previous))
	}

	return nil
}
