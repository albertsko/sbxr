package fixture

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func nativeUnitPath(home, _, label string) string {
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

func signNativeBinary(t *testing.T, binary string) {
	t.Helper()

	command := exec.CommandContext(
		t.Context(),
		"codesign",
		"--force",
		"--sign",
		"-",
		"--entitlements",
		"../../packaging/entitlements.plist",
		binary,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("sign native fixture: %v %s", err, output)
	}
}

func prepareNativeUnit(t *testing.T, _, _ string) {
	t.Helper()

	// #nosec G204 -- The domain uses the current UID and the command only inspects it.
	command := exec.CommandContext(t.Context(), "launchctl", "print", "gui/"+strconv.Itoa(os.Getuid()))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("required GUI launchd domain unavailable: %v %s", err, output)
	}
}

func restartNativeUnit(t *testing.T, label string) {
	t.Helper()

	// #nosec G204 -- The fixture builds and validates its unique label before native mutations.
	command := exec.CommandContext(
		t.Context(),
		"launchctl",
		"kickstart",
		"-k",
		"gui/"+strconv.Itoa(os.Getuid())+"/"+label,
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("restart owned launchd unit: %v %s", err, output)
	}
}

// Launches returns the native manager's cumulative daemon launch count for this job.
func (u *NativeUnit) Launches(t *testing.T) int {
	t.Helper()
	// #nosec G204 -- Inspect only the fixture's validated private native unit.
	command := exec.CommandContext(t.Context(), "launchctl", "print", "gui/"+strconv.Itoa(os.Getuid())+"/"+u.Label)

	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("read owned native launch count: %v %s", err, output)
	}

	for line := range strings.Lines(string(output)) {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "runs = ")
		if !found {
			continue
		}

		count, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}

		return count
	}

	t.Fatalf("native manager omitted launch count: %s", output)

	return 0
}
