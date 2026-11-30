package cli

import (
	"context"
	"errors"
)

// UnitStatus describes the installed daemon user unit.
type UnitStatus struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Detail    string `json:"detail,omitempty"`
}

// Installer installs and inspects the daemon user unit.
type Installer interface {
	Install(ctx context.Context) error
	Status(ctx context.Context) (UnitStatus, error)
	Stop(ctx context.Context) error
	Uninstall(ctx context.Context) error
}

// UnavailableInstaller is used until the platform unit package is wired in.
type UnavailableInstaller struct{}

// Install reports that the platform unit package is not wired in.
func (UnavailableInstaller) Install(context.Context) error {
	return errors.New("daemon unit installer is unavailable in this build")
}

// Status reports that no platform unit package is wired in.
func (UnavailableInstaller) Status(context.Context) (UnitStatus, error) {
	return UnitStatus{}, errors.New("daemon unit installer is unavailable in this build")
}

// Stop is a no-op when no platform unit package is wired in.
func (UnavailableInstaller) Stop(context.Context) error {
	return nil
}

// Uninstall reports that no platform unit package is wired in.
func (UnavailableInstaller) Uninstall(context.Context) error {
	return errors.New("daemon unit installer is unavailable in this build")
}
