package quickstart

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// restartOffline blocks registry HTTPS in the actual user-service environment, not just the CLI.
func (r *runner) restartOffline(ctx context.Context) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("reserve unavailable proxy: %w", err)
	}

	proxy := "http://" + listener.Addr().String()
	if err := listener.Close(); err != nil {
		return fmt.Errorf("close unavailable proxy: %w", err)
	}

	path := filepath.Join(r.env.Prefix, "c", "systemd", "user", "sbxr.service")
	marker := "[Service]\n"
	addition := "Environment=HTTPS_PROXY=" + proxy + "\nEnvironment=HTTP_PROXY=" + proxy +
		"\nEnvironment=NO_PROXY=localhost,127.0.0.1,::1\n"

	if runtime.GOOS == darwin {
		path = filepath.Join(r.env.Prefix, "h", "Library", "LaunchAgents", "dev.sbxr.daemon.plist")
		marker = "<key>EnvironmentVariables</key>\n<dict>\n"
		addition = "<key>HTTPS_PROXY</key><string>" + proxy + "</string>\n" +
			"<key>HTTP_PROXY</key><string>" + proxy + "</string>\n" +
			"<key>NO_PROXY</key><string>localhost,127.0.0.1,::1</string>\n"
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read private service: %w", err)
	}

	if strings.Count(string(data), marker) != 1 {
		return errors.New("private service has no unique environment insertion point")
	}

	//nolint:gosec // The harness owns this isolated service file.
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), marker, marker+addition, 1)), 0o600); err != nil {
		return fmt.Errorf("block service registry: %w", err)
	}

	commands := [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "restart", "sbxr.service"}}

	if runtime.GOOS == darwin {
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		commands = [][]string{
			{"launchctl", "bootout", domain + "/dev.sbxr.daemon"},
			{"launchctl", "bootstrap", domain, path},
		}
	}

	for _, args := range commands {
		if _, err := r.command(ctx, true, args...); err != nil {
			return err
		}
	}

	// Service bootstrap is asynchronous. A cache miss must never recover through the registry.
	readyCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	for {
		info, err := r.command(
			readyCtx,
			false,
			"docker",
			"--context",
			"sbxr-dev",
			"info",
			"--format",
			"{{.ServerVersion}}",
		)
		if err != nil {
			return err
		}

		if info.code == 0 && strings.TrimSpace(info.stdout) != "" {
			break
		}

		if err := pause(readyCtx, 100*time.Millisecond); err != nil {
			return fmt.Errorf("offline second boot failed: %w", err)
		}
	}

	_, err = r.command(ctx, true, "docker", "--context", "sbxr-dev", "volume", "inspect", "release-persistence")

	return err
}
