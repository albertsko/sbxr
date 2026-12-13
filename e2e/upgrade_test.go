package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/mod/semver"
)

func TestDaemonUpgradePreservesOwner(t *testing.T) {
	t.Parallel()

	oldCLI, newCLI := upgradeCLIs(t)
	oldVersion := strings.TrimSpace(oldCLI.run(t, 0, "--version"))
	newVersion := strings.TrimSpace(newCLI.run(t, 0, "--version"))
	oldTag := "v" + strings.TrimPrefix(oldVersion, "v")
	newTag := "v" + strings.TrimPrefix(newVersion, "v")

	if !semver.IsValid(oldTag) || !semver.IsValid(newTag) || semver.Compare(oldTag, newTag) >= 0 {
		t.Fatalf("expected increasing versions, got %q -> %q", oldVersion, newVersion)
	}

	inspector := oldCLI

	prefix := os.Getenv("SBXR_E2E_BREW_UPGRADE")
	if prefix != "" {
		// Login registration must use the stable command path, not a versioned keg.
		inspector.binary = filepath.Join(prefix, "bin", "sbxr")
		inspector.run(t, 0, configCommand, "existing", "--autostart")
	}

	oldCLI.run(t, 0, "start", "existing")
	oldCLI.probe(t, "existing", "original", "original")
	oldDaemon, owner := upgradePIDs(t, inspector, oldVersion)
	checkSession := startUpgradeSession(t, oldCLI)

	if prefix != "" {
		upgrade := exec.CommandContext(t.Context(), "../tasks/homebrew-local")

		upgrade.Env = append(os.Environ(), "SBXR_BREW_PREFIX="+prefix)

		if output, err := upgrade.CombinedOutput(); err != nil {
			t.Fatalf("upgrade private Homebrew installation: %v\n%s", err, output)
		}

		newCLI.binary = filepath.Join(prefix, "bin", "sbxr")
		if got := strings.TrimSpace(newCLI.run(t, 0, "--version")); got != newVersion {
			t.Fatalf("installed version %q, want %q", got, newVersion)
		}
	}

	newCLI.run(t, 0, "start", "fresh")

	// With separate packages, query from the old CLI to distinguish daemon and client versions.
	newDaemon, current := upgradePIDs(t, inspector, newVersion)
	if newDaemon == oldDaemon {
		t.Errorf("daemon PID %d did not change", oldDaemon)
	}

	if current != owner {
		t.Errorf("existing owner PID changed from %d to %d", owner, current)
	}

	checkSession()
	newCLI.probe(t, "existing", "original")
	newCLI.run(t, 0, "stop", "existing")

	restart := []string{startCommand, "existing"}
	if prefix != "" {
		restart = []string{"_owner", "--login"}
	}

	newCLI.run(t, 0, restart...)

	daemon, restarted := upgradePIDs(t, newCLI, newVersion)
	if daemon != newDaemon || restarted == owner {
		t.Errorf("after restart: daemon PID %d, want %d, owner PID %d, want different from %d", daemon, newDaemon, restarted, owner)
	}

	newCLI.probe(t, "existing", "original")
	newCLI.run(t, 0, "stop", "existing")
	newCLI.run(t, 0, "stop", "fresh")
}

func upgradeCLIs(t *testing.T) (lifecycleCLI, lifecycleCLI) {
	t.Helper()

	if oldBinary := os.Getenv("SBXR_E2E_OLD_BINARY"); oldBinary != "" {
		newBinary := os.Getenv("SBXR_E2E_BINARY")
		if newBinary == "" {
			t.Fatal("SBXR_E2E_OLD_BINARY requires SBXR_E2E_BINARY")
		}

		root := t.TempDir()
		oldCLI := lifecycleCLI{binary: oldBinary, root: root, env: sandbox(t, root)}
		newCLI := oldCLI
		newCLI.binary = newBinary
		archive := fixture(t, root)
		oldCLI.add(t, "existing", archive)
		oldCLI.add(t, "fresh", archive)

		return oldCLI, newCLI
	}

	if runtime.GOOS == "linux" && os.Getenv("SBXR_E2E_BINARY") != "" {
		t.Fatal("set SBXR_E2E_OLD_BINARY to an older Linux bundle's sbxr executable for the upgrade test")
	}

	cli := lifecycle(t, "existing", "fresh")

	bundle, err := filepath.Abs(filepath.Dir(cli.binary))
	if err != nil {
		t.Fatal(err)
	}

	for _, file := range []string{"Image", "initramfs.cpio", "libkrun.dylib"} {
		if err := os.Symlink(filepath.Join(bundle, file), filepath.Join(cli.root, file)); err != nil {
			t.Fatal(err)
		}
	}

	return signedCLI(t, cli, "1.9.0"), signedCLI(t, cli, "1.10.0")
}

func startUpgradeSession(t *testing.T, cli lifecycleCLI) func() {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, cli.binary, execCommand, "existing", "--", probePath, "stream", "signal")
	cmd.Env = cli.env
	cmd.Stderr = os.Stderr

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cancel()

			_ = cmd.Wait()
		}
	})

	const ready = "ready\n"

	reader := bufio.NewReader(pipe)
	if line, err := reader.ReadString('\n'); err != nil || line != ready {
		t.Fatalf("guest readiness before upgrade: %q, %v", line, err)
	}

	return func() {
		t.Helper()

		if err := cmd.Process.Signal(syscall.SIGUSR1); err != nil {
			t.Fatal(err)
		}

		if line, err := reader.ReadString('\n'); err != nil || line != "received\n" {
			t.Fatalf("guest SIGUSR1 response after upgrade: %q, %v", line, err)
		}

		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

func signedCLI(t *testing.T, cli lifecycleCLI, version string) lifecycleCLI {
	t.Helper()

	cli.binary = filepath.Join(cli.root, "sbxr-"+version)

	build := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.version="+version, "-o", cli.binary, "../cmd/sbxr")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v: %s", version, err, out)
	}

	sign := exec.CommandContext(t.Context(), "codesign", "--force", "--sign", "-", "--entitlements", "../packaging/hypervisor.plist", cli.binary)
	if out, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign %s: %v: %s", version, err, out)
	}

	return cli
}

func upgradePIDs(t *testing.T, cli lifecycleCLI, version string) (int, int) {
	t.Helper()

	var report struct {
		Checks []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			PID     int    `json:"pid"`
		} `json:"checks"`
	}

	out := cli.run(t, 0, "doctor", jsonFlag)
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}

	var daemon, owner int

	for _, check := range report.Checks {
		switch check.Name {
		case "daemon":
			if check.Version != version {
				t.Fatalf("daemon version = %q, want %q", check.Version, version)
			}

			daemon = check.PID
		case "existing owner":
			owner = check.PID
		}
	}

	if daemon <= 0 || owner <= 0 {
		t.Fatalf("missing daemon or owner PID: %s", out)
	}

	return daemon, owner
}
