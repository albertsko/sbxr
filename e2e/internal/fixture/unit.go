package fixture

import (
	"context"
	"debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unit"
)

// NativeUnit owns a disposable native user service and its private application roots.
type NativeUnit struct {
	VM
	Label   string
	Manager *unit.Manager
	Run     string
}

// NewNativeUnit builds a signed, uniquely labelled binary before installing its native unit.
func NewNativeUnit(t *testing.T) NativeUnit {
	t.Helper()
	host := NewVMWithoutDaemon(t)
	values := make(map[string]string)

	for _, item := range host.Env {
		key, value, _ := strings.Cut(item, "=")
		values[key] = value
	}

	home := values["HOME"]
	label := "dev.sbxr.e2e." + filepath.Base(home)

	root := filepath.Join(home, "bin")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(root, "sbxr-0.2.0")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary,
		"-ldflags=-X main.version=0.2.0 -X github.com/albertsko/sbxr/internal/local/unit.defaultLabel="+label,
		"./cmd/sbxr")
	build.Dir = "../.."

	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build native fixture: %v\n%s", err, output)
	}

	signNativeBinary(t, binary)

	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	linked := false

	for _, setting := range info.Settings {
		if setting.Key == "-ldflags" && strings.Contains(setting.Value, "unit.defaultLabel="+label) {
			linked = true
			break
		}
	}

	if !linked {
		t.Fatal("disposable binary does not declare the private unit label")
	}

	if err := os.Symlink(
		filepath.Join(filepath.Dir(host.Binary), "libexec"),
		filepath.Join(root, "libexec"),
	); err != nil {
		t.Fatal(err)
	}

	host.Binary = filepath.Join(root, "sbxr")
	if err := os.Symlink(binary, host.Binary); err != nil {
		t.Fatal(err)
	}

	manager, err := unit.New(unit.Options{
		Executable: host.Binary, Home: home, ConfigHome: values["XDG_CONFIG_HOME"], StateHome: values["XDG_STATE_HOME"],
		Label: label, Environment: map[string]string{
			"HOME": home, "XDG_CONFIG_HOME": values["XDG_CONFIG_HOME"], "XDG_STATE_HOME": values["XDG_STATE_HOME"],
			"XDG_CACHE_HOME": values["XDG_CACHE_HOME"], "XDG_RUNTIME_DIR": values["XDG_RUNTIME_DIR"],
		}, Logger: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	want := nativeUnitPath(home, values["XDG_CONFIG_HOME"], label)
	if manager.Path() != want || label == "dev.sbxr.daemon" || filepath.Base(want) == "sbxr.service" {
		t.Fatalf("unsafe native unit: %s (%s)", manager.Path(), label)
	}

	dirs, err := paths.ResolveEnvironment(
		home,
		func(key string) (string, bool) { value, ok := values[key]; return value, ok },
	)
	if err != nil {
		t.Fatal(err)
	}

	result := NativeUnit{VM: host, Label: label, Manager: manager, Run: dirs.Runtime}
	prepareNativeUnit(t, manager.Path(), label)
	// Uninstall before the manager search-path link and application roots are removed.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		if err := manager.Uninstall(ctx); err != nil {
			t.Errorf("remove owned native unit: %v", err)
		}
	})

	if output := host.MustRun(t, "daemon", "install"); output != "install: "+manager.Path()+"\n" {
		t.Fatalf("installed unexpected native unit: %q", output)
	}

	result.Wait(t, "0.2.0")

	return result
}

// Wait requires the native manager to rediscover the fixture daemon at the expected version.
func (u NativeUnit) Wait(t *testing.T, version string) {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	var (
		got string
		err error
	)
	for time.Now().Before(deadline) {
		got, err = (daemon.Client{Run: u.Run}).Probe(t.Context())
		if err == nil && got == version {
			return
		}

		time.Sleep(25 * time.Millisecond)
	}

	data, _ := os.ReadFile(filepath.Join(u.State, "daemon.log"))
	t.Fatalf("native daemon version: got %q want %q: %v\n%s", got, version, err, data)
}

// Restart uses the native manager's explicit restart operation on the owned unit.
func (u NativeUnit) Restart(t *testing.T) {
	t.Helper()
	restartNativeUnit(t, u.Label)
	u.Wait(t, "0.2.0")
}

// Upgrade atomically changes the unresolved invocation path to a second signed version.
func (u NativeUnit) Upgrade(t *testing.T) {
	t.Helper()

	binary := filepath.Join(filepath.Dir(u.Binary), "sbxr-0.2.1")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary,
		"-ldflags=-X main.version=0.2.1 -X github.com/albertsko/sbxr/internal/local/unit.defaultLabel="+u.Label,
		"./cmd/sbxr")
	build.Dir = "../.."

	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build upgraded fixture: %v\n%s", err, output)
	}

	signNativeBinary(t, binary)

	temporary := u.Binary + ".next"
	if err := os.Symlink(binary, temporary); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(temporary, u.Binary); err != nil {
		t.Fatal(err)
	}
}

// Stop simulates intentional session shutdown without removing the private unit file.
func (u NativeUnit) Stop(t *testing.T) {
	t.Helper()

	if err := u.Manager.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// Start simulates login through the native manager.
func (u NativeUnit) Start(t *testing.T) {
	t.Helper()

	if err := u.Manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}

	u.Wait(t, "0.2.0")
}
