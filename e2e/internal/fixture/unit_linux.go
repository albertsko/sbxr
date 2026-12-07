package fixture

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func nativeUnitPath(_, config, label string) string {
	return filepath.Join(config, "systemd", "user", label+".service")
}

func signNativeBinary(_ *testing.T, _ string) {}

func prepareNativeUnit(t *testing.T, path, label string) {
	t.Helper()

	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Fatal("required real user session bus address is missing")
	}

	command := exec.CommandContext(t.Context(), "systemctl", "--user", "show-environment")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("required user systemd manager unavailable: %v %s", err, output)
	}
	// The manager retains its real search path while sbxr uses a private XDG config root.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}

	link := filepath.Join(config, "systemd", "user", label+".service")
	// #nosec G703 -- The path uses the real config root and the fixture's validated unique label.
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		// #nosec G703 -- Remove only the uniquely named link created by this fixture.
		_ = os.Remove(link)

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if output, err := exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload").
			CombinedOutput(); err != nil {
			t.Errorf("reload after owned link removal: %v %s", err, output)
		}
	})
}

func restartNativeUnit(t *testing.T, label string) {
	t.Helper()

	// #nosec G204 -- The fixture builds and validates its unique label before native mutations.
	command := exec.CommandContext(t.Context(), "systemctl", "--user", "restart", label+".service")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("restart owned systemd unit: %v %s", err, output)
	}
}
