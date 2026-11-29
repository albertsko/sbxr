//go:build darwin

package unit

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const launchdBootoutTimeout = 60 * time.Second

type launchctlCommand func(context.Context, ...string) error

func (manager *Manager) install(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(manager.logPath()), 0o700); err != nil {
		return fmt.Errorf("create daemon log directory: %w", err)
	}

	if err := writeUnit(manager.Path(), manager.launchdPlist()); err != nil {
		return err
	}

	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if status.Loaded {
		if err := manager.bootout(ctx); err != nil {
			return err
		}
	}

	if err := manager.command(ctx, "bootstrap", manager.domain(), manager.Path()); err != nil {
		return err
	}

	return nil
}

func (manager *Manager) uninstall(ctx context.Context) error {
	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if status.Loaded {
		if err := manager.bootout(ctx); err != nil {
			return err
		}
	}

	if err := os.Remove(manager.Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove launchd user agent: %w", err)
	}

	return nil
}

func (manager *Manager) start(ctx context.Context) error {
	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if !status.Installed {
		return errors.New("launchd user agent is not installed")
	}

	if !status.Loaded {
		return manager.command(ctx, "bootstrap", manager.domain(), manager.Path())
	}

	return manager.command(ctx, "kickstart", "-k", manager.service())
}

func (manager *Manager) stop(ctx context.Context) error {
	status, err := manager.status(ctx)
	if err != nil {
		return err
	}

	if !status.Loaded {
		return nil
	}

	return manager.bootout(ctx)
}

func (manager *Manager) status(ctx context.Context) (Status, error) {
	_, statErr := os.Stat(manager.Path())

	installed := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Status{}, fmt.Errorf("inspect launchd user agent: %w", statErr)
	}

	output, err := exec.CommandContext(ctx, "/bin/launchctl", "print", manager.service()).CombinedOutput() //nolint:gosec // The path is fixed and service validates the UID and label.
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return Status{
				Installed: installed,
				Loaded:    false,
				Running:   false,
				PID:       0,
			}, nil
		}

		return Status{}, fmt.Errorf("inspect launchd user agent: %w", err)
	}

	status := Status{
		Installed: installed,
		Loaded:    true,
		Running:   false,
		PID:       0,
	}

	for line := range strings.Lines(string(output)) {
		line = strings.TrimSpace(line)

		value, ok := strings.CutPrefix(line, "pid = ")
		if !ok {
			continue
		}

		pid, err := parsePID(value)
		if err != nil {
			return Status{}, err
		}

		status.PID = pid
		status.Running = pid > 0
	}

	return status, nil
}

func (manager *Manager) bootout(ctx context.Context) error {
	return manager.bootoutWithTimeout(ctx, launchdBootoutTimeout, manager.command)
}

func (manager *Manager) bootoutWithTimeout(
	ctx context.Context,
	timeout time.Duration,
	command launchctlCommand,
) error {
	stopCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	service := manager.service()

	err := command(stopCtx, "bootout", "--wait", service)
	if err == nil {
		return nil
	}

	if errors.Is(stopCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("launchd service %s daemon did not exit before shutdown deadline: %w", service, stopCtx.Err())
	}

	return err
}

func (manager *Manager) command(ctx context.Context, args ...string) error {
	output, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}

	return nil
}

func (manager *Manager) domain() string {
	return "gui/" + strconv.Itoa(os.Getuid())
}

func (manager *Manager) service() string {
	return manager.domain() + "/" + manager.label
}

func (manager *Manager) launchdPlist() []byte {
	var output bytes.Buffer
	output.WriteString(xml.Header)
	output.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" ")
	output.WriteString("\"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	output.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writePlistString(&output, "Label", manager.label)
	output.WriteString("<key>ProgramArguments</key>\n<array>\n")
	writePlistValue(&output, manager.executable)
	writePlistValue(&output, "__daemon")
	output.WriteString("</array>\n")
	output.WriteString("<key>RunAtLoad</key>\n<true/>\n")
	output.WriteString("<key>KeepAlive</key>\n<dict>\n")
	output.WriteString("<key>SuccessfulExit</key>\n<false/>\n")
	output.WriteString("</dict>\n")
	output.WriteString("<key>AbandonProcessGroup</key>\n<true/>\n")
	output.WriteString("<key>ExitTimeOut</key>\n<integer>30</integer>\n")
	output.WriteString("<key>ThrottleInterval</key>\n<integer>1</integer>\n")
	output.WriteString("<key>ProcessType</key>\n<string>Background</string>\n")
	output.WriteString("<key>Umask</key>\n<integer>63</integer>\n")

	if len(manager.environment) != 0 {
		output.WriteString("<key>EnvironmentVariables</key>\n<dict>\n")

		for _, name := range slices.Sorted(maps.Keys(manager.environment)) {
			writePlistString(&output, name, manager.environment[name])
		}

		output.WriteString("</dict>\n")
	}

	writePlistString(&output, "StandardOutPath", manager.logPath())
	writePlistString(&output, "StandardErrorPath", manager.logPath())
	output.WriteString("</dict>\n</plist>\n")

	return output.Bytes()
}

func writePlistString(output *bytes.Buffer, key, value string) {
	output.WriteString("<key>")
	_ = xml.EscapeText(output, []byte(key))
	output.WriteString("</key>\n")
	writePlistValue(output, value)
}

func writePlistValue(output *bytes.Buffer, value string) {
	output.WriteString("<string>")
	_ = xml.EscapeText(output, []byte(value))
	output.WriteString("</string>\n")
}
