package host

import (
	"context"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const darwin = "darwin"

// InstallService registers the single per-user daemon with the OS supervisor.
func InstallService(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate sbxr: %w", err)
	}

	if path, err := exec.LookPath("sbxr"); err == nil && filepath.IsAbs(path) {
		if original, e := filepath.EvalSymlinks(path); e == nil && original == exe {
			exe = path
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("locate home directory: %w", err)
	}

	var (
		path, body string
		commands   [][]string
	)

	if runtime.GOOS == darwin {
		path = filepath.Join(home, "Library", "LaunchAgents", "com.github.albertsko.sbxr.plist")
		domain := "gui/" + strconv.Itoa(os.Getuid())
		body = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.github.albertsko.sbxr</string>
<key>ProgramArguments</key><array><string>%s</string><string>daemon</string><string>--wait</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
</dict></plist>
`, html.EscapeString(exe))

		commands = [][]string{{"/bin/launchctl", "bootstrap", domain, path}}
		if exec.CommandContext(ctx, "/bin/launchctl", "print", domain+"/com.github.albertsko.sbxr").Run() == nil { //nolint:gosec // The launchd domain uses the numeric uid.
			commands = nil
		}
	} else {
		config, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("locate systemd user directory: %w", err)
		}

		path = filepath.Join(config, "systemd", "user", "sbxr.service")
		quoted := strconv.Quote(strings.NewReplacer("%", "%%", "$", "$$").Replace(exe))
		body = "[Unit]\nDescription=sbxr per-user host VM daemon\n[Service]\nExecStart=" + quoted + " daemon --wait\nRestart=always\nRestartSec=1\n[Install]\nWantedBy=default.target\n"
		commands = [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", "sbxr.service"}}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create service directory: %w", err)
	}

	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("install service definition: %w", err)
	}

	for _, args := range commands {
		if data, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput(); err != nil { //nolint:gosec // Commands and arguments are selected above.
			return fmt.Errorf("register sbxr service: %s: %w", data, err)
		}
	}

	return nil
}
