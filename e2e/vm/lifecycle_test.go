package vm_test

import (
	"encoding/json/v2"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	lifecycleName = "lifecycle"
	otherName     = "other"
)

func TestLifecycle(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.WorkloadImage(t)
	for _, name := range []string{lifecycleName, otherName} {
		host.MustRun(t, "vm", "create", name, "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
		host.StopOnCleanup(t, name)
	}

	shutdown()
	// The registry is gone. Both VMs must boot only from their installed definitions.
	started := make(chan error, 2)

	for _, name := range []string{lifecycleName, otherName} {
		go func() { _, err := host.Command(t, "vm", "start", name); started <- err }()
	}

	store := vmstore.Store{State: host.State}
	deadline := time.Now().Add(10 * time.Second)

	for {
		lock, err := store.Lock(lifecycleName)
		if errors.Is(err, vmstore.ErrBusy) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		lock.Close()

		if time.Now().After(deadline) {
			t.Fatal("start never acquired disk ownership")
		}

		time.Sleep(time.Millisecond)
	}

	if output, err := host.Command(t, "vm", "rm", lifecycleName); err == nil || !strings.Contains(output, "busy") {
		t.Fatalf("rm racing start: %v %s", err, output)
	}

	for range 2 {
		if err := <-started; err != nil {
			t.Fatalf("offline simultaneous start: %v", err)
		}
	}

	status := host.MustRun(t, "vm", "ls", "--json")
	if strings.Count(status, `"state":"running"`) != 2 {
		t.Fatalf("live status: %s", status)
	}

	if output, err := host.Command(t, "vm", "start", lifecycleName); err == nil || !strings.Contains(output, "busy") {
		t.Fatalf("start collision: %v %s", err, output)
	}

	if output, err := host.Command(t, "vm", "rm", lifecycleName); err == nil || !strings.Contains(output, "busy") {
		t.Fatalf("rm live disk: %v %s", err, output)
	}

	waitConsole(t, host, lifecycleName, "READY")
	host.MustRun(t, "vm", "stop", lifecycleName)
	host.MustRun(t, "vm", "stop", lifecycleName)

	console := readConsole(t, host, lifecycleName)
	for _, want := range []string{"uid=123 gid=456 hostname=lifecycle", "STOP SIGNAL"} {
		if !strings.Contains(console, want) {
			t.Fatalf("missing %q in workload console:\n%s", want, console)
		}
	}

	host.MustRun(t, "vm", "start", lifecycleName)
	waitConsole(t, host, lifecycleName, "READY")

	if strings.Contains(readConsole(t, host, lifecycleName), "STOP SIGNAL") {
		t.Fatal("restart did not truncate console")
	}

	killHost(t, host, lifecycleName, false)
	waitStopped(t, host, lifecycleName)
	host.MustRun(t, "vm", "start", lifecycleName)
	killHost(t, host, lifecycleName, true)
	waitStopped(t, host, lifecycleName)
	// A failed executable leaves the guest available and returns a launch diagnostic.
	changeConfig(t, host, func(config *vm.Config) { config.DiskGiB = 2 })

	if output, err := host.Command(
		t,
		"vm",
		"start",
		lifecycleName,
	); err == nil ||
		!strings.Contains(output, "disk_gib") {
		t.Fatalf("edited disk_gib: %v %s", err, output)
	}

	changeConfig(t, host, func(config *vm.Config) { config.DiskGiB = 1 })
	changeConfig(t, host, func(config *vm.Config) {
		config.Image.Config.User = "0:0"
		config.Image.Config.Cmd = []string{"cgroups"}
	})
	host.MustRun(t, "vm", "start", lifecycleName)
	waitConsole(t, host, lifecycleName, "CGROUP OK")
	host.MustRun(t, "vm", "stop", lifecycleName)
	changeConfig(
		t,
		host,
		func(config *vm.Config) { config.Image.Config.Entrypoint = []string{"/missing"} },
	)

	if output, err := host.Command(
		t,
		"vm",
		"start",
		lifecycleName,
	); err == nil ||
		!strings.Contains(output, "missing") {
		t.Fatalf("missing entrypoint: %v %s", err, output)
	}

	status = host.MustRun(t, "vm", "ls", "--json")
	if !strings.Contains(status, `"workload":"failed"`) {
		t.Fatalf("failed workload status: %s", status)
	}

	host.MustRun(t, "vm", "stop", lifecycleName)
	changeConfig(t, host, func(config *vm.Config) {
		config.Image.Config.Entrypoint = []string{"/workload"}
		config.Image.Config.Cmd = []string{"exit42"}
	})
	host.MustRun(t, "vm", "start", lifecycleName)
	waitList(t, host, `"exit_code":42`)
	host.MustRun(t, "vm", "stop", lifecycleName)
	changeConfig(
		t,
		host,
		func(config *vm.Config) { config.Image.Config.Entrypoint = nil; config.Image.Config.Cmd = nil },
	)
	host.MustRun(t, "vm", "start", lifecycleName)
	waitList(t, host, `"workload":"none"`)
	host.MustRun(t, "vm", "stop", lifecycleName)
	host.MustRun(t, "vm", "stop", otherName, "--force")

	for _, name := range []string{lifecycleName, otherName} {
		host.MustRun(t, "vm", "rm", name)
	}

	if got := strings.TrimSpace(host.MustRun(t, "vm", "ls", "--json")); got != "[]" {
		t.Fatalf("remaining VMs: %s", got)
	}
}

func changeConfig(t *testing.T, host fixture.VM, change func(*vm.Config)) {
	t.Helper()

	path := filepath.Join(host.State, "vms", lifecycleName, "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	change(&config)

	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readConsole(t *testing.T, host fixture.VM, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(host.State, "vms", name, "console.log"))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func waitConsole(t *testing.T, host fixture.VM, name, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(readConsole(t, host, name), want) {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("console lacks %q:\n%s", want, readConsole(t, host, name))
}

func waitList(t *testing.T, host fixture.VM, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	var output string
	for time.Now().Before(deadline) {
		output = host.MustRun(t, "vm", "ls", "--json")
		if strings.Contains(output, want) {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("list lacks %q: %s", want, output)
}

func killHost(t *testing.T, host fixture.VM, name string, child bool) {
	t.Helper()

	home := filepath.Dir(filepath.Dir(host.State))

	run := filepath.Join(home, "run", "sbxr")
	if runtime.GOOS == "darwin" {
		run = filepath.Join(home, ".sbxr", "run")
	}

	for _, socket := range []string{"ctl.sock", "agent.sock"} {
		info, err := os.Stat(filepath.Join(run, "vms", name, socket))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("socket permissions: %v, %v", info, err)
		}
	}

	info, err := os.Stat(filepath.Join(run, "vms", name))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("socket directory permissions: %v, %v", info, err)
	}

	conn, err := net.DialUnix(
		"unix",
		nil,
		&net.UnixAddr{Name: filepath.Join(run, "vms", name, "ctl.sock"), Net: "unix"},
	)
	if err != nil {
		t.Fatal(err)
	}

	peer, err := unixpeer.Credentials(conn)
	conn.Close()

	if err != nil {
		t.Fatal(err)
	}

	pid := peer.PID
	if child {
		output, err := exec.CommandContext(t.Context(), "pgrep", "-P", strconv.Itoa(pid)).Output()
		if err != nil {
			t.Fatal(err)
		}

		pid, err = strconv.Atoi(strings.TrimSpace(string(output)))
		if err != nil {
			t.Fatal(err)
		}
	}

	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

func waitStopped(t *testing.T, host fixture.VM, name string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		output, err := host.Command(t, "vm", "ls", "--json")
		if err == nil && strings.Contains(output, `"name":"`+name+`","state":"stopped"`) {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatal("killed host/child retained disk ownership")
}
