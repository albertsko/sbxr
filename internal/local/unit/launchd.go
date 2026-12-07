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
	"slices"
	"strconv"
	"strings"
	"time"
)

const launchdBootoutTimeout = 60 * time.Second

func (manager *Manager) install(ctx context.Context) error {
	if err := manager.prepareLog(); err != nil {
		return err
	}

	if err := writeUnit(manager.Path(), manager.launchdPlist()); err != nil {
		return err
	}

	status, loaded, err := manager.inspect(ctx)
	if err != nil {
		return err
	}

	if !status.Loaded {
		return manager.command(ctx, "bootstrap", manager.domain(), manager.Path())
	}

	if manager.matchesLoaded(loaded) {
		return manager.command(ctx, "kickstart", manager.service())
	}

	if status.Running {
		return ErrReloadRequired
	}

	if err := manager.bootout(ctx); err != nil {
		return err
	}

	return manager.command(ctx, "bootstrap", manager.domain(), manager.Path())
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

	return manager.command(ctx, "kickstart", manager.service())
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
	status, _, err := manager.inspect(ctx)
	return status, err
}

func (manager *Manager) inspect(ctx context.Context) (Status, []byte, error) {
	_, statErr := os.Stat(manager.Path())

	installed := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return Status{}, nil, fmt.Errorf("inspect launchd user agent: %w", statErr)
	}

	//nolint:gosec // The path is fixed and service validates the UID and label.
	output, err := exec.CommandContext(ctx, "/bin/launchctl", "print", manager.service()).
		CombinedOutput()
	if err != nil {
		if launchdServiceAbsent(output, err) {
			return Status{
				Installed: installed,
				Loaded:    false,
				Running:   false,
				PID:       0,
			}, nil, nil
		}

		return Status{
			Installed: installed, Loaded: false, Running: false, PID: 0,
		}, nil, fmt.Errorf(
			"inspect launchd user agent: %w: %s",
			err,
			strings.TrimSpace(string(output)),
		)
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
			return Status{}, nil, err
		}

		status.PID = pid
		status.Running = pid > 0
	}

	return status, output, nil
}

func (manager *Manager) bootout(ctx context.Context) error {
	return manager.bootoutWithTimeout(ctx, launchdBootoutTimeout)
}

func (manager *Manager) bootoutWithTimeout(ctx context.Context, timeout time.Duration) error {
	stopCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	service := manager.service()

	err := manager.command(stopCtx, "bootout", "--wait", service)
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

func launchdServiceAbsent(output []byte, err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && exit.ExitCode() == 113 && strings.Contains(string(output), "Could not find service")
}

func (manager *Manager) matchesLoaded(output []byte) bool {
	text := string(output)

	arguments := "\t\t" + manager.executable + "\n\t\t__daemon\n"
	if launchdBlock(text, "arguments") != arguments {
		return false
	}

	if !strings.Contains(text, "\tprogram = "+manager.executable+"\n") {
		return false
	}

	if launchdBlock(text, "semaphores") != "\t\tsuccessful exit => 0\n" {
		return false
	}

	for _, setting := range []string{"\texit timeout = 30\n", "\tumask = 77\n"} {
		if !strings.Contains(text, setting) {
			return false
		}
	}

	properties := ""

	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(line, "\tproperties = "); ok {
			properties = strings.TrimSuffix(value, "\n")
		}
	}

	for _, flag := range []string{"runatload", "abandon process group"} {
		if !slices.Contains(strings.Split(properties, " | "), flag) {
			return false
		}
	}

	for _, key := range []string{"stdout path", "stderr path"} {
		if !strings.Contains(text, "\t"+key+" = "+manager.logPath()+"\n") {
			return false
		}
	}

	environment := make(map[string]string)

	for line := range strings.Lines(launchdBlock(text, "environment")) {
		key, value, ok := strings.Cut(strings.TrimPrefix(strings.TrimSuffix(line, "\n"), "\t\t"), " => ")
		if !ok {
			return false
		}

		environment[key] = value
	}
	// Launchd adds these entries independently of the plist's configured environment.
	for _, key := range []string{"OSLogRateLimit", "XPC_SERVICE_NAME"} {
		if _, configured := manager.environment[key]; !configured {
			delete(environment, key)
		}
	}

	return maps.Equal(environment, manager.environment)
}

func launchdBlock(text, name string) string {
	_, rest, found := strings.Cut(text, "\n\t"+name+" = {\n")
	if !found {
		return ""
	}

	block, _, _ := strings.Cut(rest, "\t}\n")

	return block
}
