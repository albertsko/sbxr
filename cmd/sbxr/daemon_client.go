package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unit"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/spf13/cobra"
)

func daemonAbsent(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// daemonUnitStarter is the part of the native unit manager that vm start uses.
type daemonUnitStarter interface {
	Path() string
	Status(ctx context.Context) (unit.Status, error)
	Start(ctx context.Context) error
}

func ensureDaemon(ctx context.Context, store vmstore.Store, manager daemonUnitStarter) (daemon.Client, error) {
	client, running, err := ensureDaemonRunning(ctx, store, manager)
	if err != nil {
		return client, err
	}

	if err := daemon.UpgradeObserved(ctx, client, running, buildVersion()); err != nil {
		return client, fmt.Errorf("upgrade daemon: %w", err)
	}

	return client, nil
}

// ensureDaemonRunning returns a client and the version of the daemon that answered readiness.
// A missing, refused or interrupted connection means the daemon is not up yet or is being replaced.
func ensureDaemonRunning(
	ctx context.Context, store vmstore.Store, manager daemonUnitStarter,
) (daemon.Client, string, error) {
	client := daemon.Client{Run: store.Run}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if running, err := client.Observe(ctx); err == nil {
		return client, running, nil
	} else if !daemon.Unavailable(err) {
		return client, "", fmt.Errorf("probe daemon: %w", err)
	}

	if manager == nil {
		native, _, err := daemonUnit()
		if err != nil {
			return client, "", err
		}

		manager = native
	}

	if _, err := os.Stat(manager.Path()); errors.Is(err, os.ErrNotExist) {
		return client, "", errors.New("daemon is not installed. Run sbxr daemon install")
	} else if err != nil {
		return client, "", fmt.Errorf("inspect daemon unit file: %w", err)
	}

	status, err := manager.Status(ctx)
	if err != nil {
		return client, "", fmt.Errorf("inspect daemon unit: %w", err)
	}

	if !status.Installed {
		return client, "", errors.New("daemon is not installed. Run sbxr daemon install")
	}

	if err := manager.Start(ctx); err != nil {
		return client, "", fmt.Errorf("start daemon unit: %w", err)
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		if running, err := client.Observe(ctx); err == nil {
			return client, running, nil
		} else if !daemon.Unavailable(err) {
			return client, "", fmt.Errorf("wait for daemon: %w", err)
		}

		select {
		case <-ctx.Done():
			return client, "", fmt.Errorf("wait for daemon: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func listVMs(ctx context.Context, store vmstore.Store) ([]daemon.Entry, error) {
	entries, _, err := (daemon.Client{Run: store.Run}).List(ctx)
	if daemonAbsent(err) || errors.Is(err, daemon.ErrResponseTooLarge) {
		entries, err = daemon.List(ctx, store)
	}

	if err != nil {
		return nil, fmt.Errorf("list VM inventory: %w", err)
	}

	return entries, nil
}

type upgradeFailureKey struct{}

type upgradeFailure struct {
	err      error
	reported bool
}

// addUpgradePreflight wraps command execution so Cobra validates arguments and flags first.
func addUpgradePreflight(parent *cobra.Command) {
	for _, command := range parent.Commands() {
		if command.Hidden || command.Name() == "help" || command.Name() == "completion" ||
			(parent.Name() == "daemon" && command.Name() == "uninstall") {
			continue
		}

		addUpgradePreflight(command)

		run := command.RunE
		if run == nil {
			continue
		}

		command.RunE = func(command *cobra.Command, args []string) error {
			store, err := commandStore()
			if err == nil {
				err = daemon.Upgrade(command.Context(), daemon.Client{Run: store.Run}, buildVersion())
			}

			if err != nil && command.Name() == "doctor" {
				failure := &upgradeFailure{err: err, reported: false}
				command.SetContext(context.WithValue(command.Context(), upgradeFailureKey{}, failure))

				result := run(command, args)
				if !failure.reported {
					_, _ = fmt.Fprintf(command.ErrOrStderr(), "sbxr: daemon upgrade: %v\n", err)
				}

				return result
			}

			if err != nil {
				if command.Parent().Name() == "vm" && command.Name() == "start" {
					return fmt.Errorf("daemon upgrade: %w", err)
				}

				_, _ = fmt.Fprintf(command.ErrOrStderr(), "sbxr: daemon upgrade: %v\n", err)
			}

			return run(command, args)
		}
	}
}
