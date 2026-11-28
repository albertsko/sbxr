package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unit"
)

type unitInstaller struct {
	once    sync.Once
	environ []string
	manager *unit.Manager
	err     error
}

func newUnitInstaller(environ []string) *unitInstaller {
	return &unitInstaller{
		once:    sync.Once{},
		environ: append([]string(nil), environ...),
		manager: nil,
		err:     nil,
	}
}

func (installer *unitInstaller) Install(ctx context.Context) error {
	manager, err := installer.unitManager()
	if err != nil {
		return err
	}

	if err := manager.Install(ctx); err != nil {
		return fmt.Errorf("install daemon user unit: %w", err)
	}

	return nil
}

func (installer *unitInstaller) Status(ctx context.Context) (localcli.UnitStatus, error) {
	manager, err := installer.unitManager()
	if err != nil {
		return localcli.UnitStatus{}, err
	}

	status, err := manager.Status(ctx)
	if err != nil {
		return localcli.UnitStatus{}, fmt.Errorf("get daemon user unit status: %w", err)
	}

	return localcli.UnitStatus{
		Installed: status.Installed,
		Running:   status.Running,
		Detail:    manager.Path(),
	}, nil
}

func (installer *unitInstaller) Stop(ctx context.Context) error {
	manager, err := installer.unitManager()
	if err != nil {
		return err
	}

	status, err := manager.Status(ctx)
	if err != nil {
		return fmt.Errorf("get daemon user unit status before stop: %w", err)
	}

	if !status.Installed && !status.Loaded {
		return nil
	}

	if err := manager.Stop(ctx); err != nil {
		return fmt.Errorf("stop daemon user unit: %w", err)
	}

	return nil
}

func (installer *unitInstaller) Uninstall(ctx context.Context) error {
	manager, err := installer.unitManager()
	if err != nil {
		return err
	}

	if err := manager.Uninstall(ctx); err != nil {
		return fmt.Errorf("uninstall daemon user unit: %w", err)
	}

	return nil
}

func (installer *unitInstaller) unitManager() (*unit.Manager, error) {
	installer.once.Do(func() {
		installer.manager, installer.err = configureUnitManager(installer.environ)
	})

	return installer.manager, installer.err
}

func configureUnitManager(environ []string) (*unit.Manager, error) {
	dirs, err := paths.Resolve()
	if err != nil {
		return nil, fmt.Errorf("resolve unit directories: %w", err)
	}

	executable, err := executablePath()
	if err != nil {
		return nil, err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve unit home directory: %w", err)
	}

	environment := map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": filepath.Dir(dirs.Config),
		"XDG_STATE_HOME":  filepath.Dir(dirs.State),
		"XDG_CACHE_HOME":  filepath.Dir(dirs.Cache),
		"XDG_RUNTIME_DIR": filepath.Dir(dirs.Runtime),
	}
	if dockerConfig := environmentValue(environ, "DOCKER_CONFIG"); dockerConfig != "" {
		environment["DOCKER_CONFIG"] = dockerConfig
	}

	manager, err := unit.New(unit.Options{
		Executable:  executable,
		Home:        home,
		ConfigHome:  filepath.Dir(dirs.Config),
		StateHome:   filepath.Dir(dirs.State),
		Label:       "",
		Environment: environment,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		return nil, fmt.Errorf("configure daemon user unit for %s: %w", runtime.GOOS, err)
	}

	return manager, nil
}
