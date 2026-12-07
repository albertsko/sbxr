package daemon_test

import (
	"bufio"
	"encoding/json/v2"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	daemonRunning     = "running"
	daemonStopped     = "stopped"
	lifecycleRootUser = "0:0"
)

var shutdownNames = []string{"alpha", "beta"}

//nolint:paralleltest // Exercise one disposable native unit and its shutdown in order.
func TestDaemonNativeRestart(t *testing.T) {
	host := fixture.NewNativeUnit(t)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	host.MustRun(t, "vm", "create", "restart", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "restart")
	host.MustRun(t, "vm", "start", "restart")

	before, err := host.Manager.Status(t.Context())
	if err != nil || before.PID == 0 {
		t.Fatalf("native unit before restart: %+v %v", before, err)
	}

	host.Restart(t)

	deadline := time.Now().Add(10 * time.Second)
	restarted := false

	for time.Now().Before(deadline) {
		after, err := host.Manager.Status(t.Context())
		if err == nil && after.PID != 0 && after.PID != before.PID {
			restarted = true
			break
		}

		time.Sleep(25 * time.Millisecond)
	}

	if !restarted {
		t.Fatal("native restart did not replace the daemon process")
	}

	output := host.MustRun(t, "vm", "ls", "--json")

	var entries []daemon.Entry
	if err := json.Unmarshal([]byte(output), &entries); err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 || entries[0].Name != "restart" || entries[0].State != daemonStopped {
		t.Fatalf("intentional native restart must gracefully stop autostart-off VM: %+v", entries)
	}

	logs := host.MustRun(t, "vm", "logs", "restart")
	if !strings.Contains(logs, "STOP SIGNAL") {
		t.Fatalf("native restart lost graceful workload stop: %s", logs)
	}
}

//nolint:paralleltest // Session stop/start must use the same private unit and definitions.
func TestDaemonAutostart(t *testing.T) {
	host := fixture.NewNativeUnit(t)
	checkLinger(t, host.VM)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	for _, name := range []string{"autostart-on", "autostart-off", "failed", "corrupt"} {
		createVM(t, host.VM, ref, name)
	}

	host.MustRun(t, "vm", "autostart", "autostart-on", "on")
	host.MustRun(t, "vm", "autostart", "failed", "on")
	editConfig(t, host.VM, "failed", func(config *vm.Config) { config.Image.Config.Cmd = []string{"exit42"} })

	path := filepath.Join(host.State, "vms", "corrupt", "vm.json")
	if err := os.WriteFile(path, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}

	host.Stop(t)
	host.Start(t)
	waitInventory(t, host, func(entries []daemon.Entry) bool {
		states := make(map[string]string)
		for _, entry := range entries {
			states[entry.Name] = entry.State
		}

		return states["autostart-on"] == daemonRunning && states["autostart-off"] == daemonStopped &&
			states["failed"] == daemonRunning
	})
	waitInventory(t, host, func(entries []daemon.Entry) bool {
		for _, entry := range entries {
			if entry.Name == "failed" {
				return entry.ExitCode != nil && *entry.ExitCode == 42
			}
		}

		return false
	})
	failedIdentity := host.HostProcess(t, "failed")

	time.Sleep(1100 * time.Millisecond) // A crashed workload must not cause native service or autostart retries.

	if got := host.HostProcess(t, "failed"); got != failedIdentity {
		t.Fatalf("failed workload retried: %+v -> %+v", failedIdentity, got)
	}

	logs := host.MustRun(t, "vm", "logs", "failed")
	if strings.Count(logs, "IDENTITY uid=") != 1 {
		t.Fatalf("workload retried: %s", logs)
	}

	host.MustRun(t, "vm", "stop", "autostart-on")
	host.MustRun(t, "vm", "autostart", "autostart-on", "off")
	host.Stop(t)
	host.Start(t)
	waitInventory(t, host, func(entries []daemon.Entry) bool {
		for _, entry := range entries {
			if entry.Name == "autostart-on" {
				return entry.State == daemonStopped
			}
		}

		return false
	})
}

func checkLinger(t *testing.T, host fixture.VM) {
	t.Helper()

	if runtime.GOOS != "linux" {
		return
	}

	args := []string{"show-user", strconv.Itoa(os.Getuid()), "--property=Linger", "--value"}

	before, err := exec.CommandContext(t.Context(), "loginctl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("read real linger policy: %v %s", err, before)
	}

	output, _ := host.Command(t, "doctor", "--json")

	var report lingerReport
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("doctor linger output: %v %s", err, output)
	}

	found := false

	for _, check := range report.Checks {
		if check.Name != "linger" {
			continue
		}

		found = true

		if strings.TrimSpace(string(before)) != "yes" && !strings.Contains(check.Hint, "loginctl enable-linger") {
			t.Fatalf("missing linger hint: %+v", check)
		}
	}

	if !found {
		t.Fatal("doctor omitted linger state")
	}

	after, err := exec.CommandContext(t.Context(), "loginctl", args...).CombinedOutput()
	if err != nil || string(after) != string(before) {
		t.Fatalf("doctor changed linger policy: %q -> %q (%v)", before, after, err)
	}
}

//nolint:paralleltest // Compare persisted shutdown bytes from two concurrently stopped guests.
func TestDaemonParallelLogout(t *testing.T) {
	host := fixture.NewNativeUnit(t)

	ref, shutdown := fixture.WorkloadImage(t, "lifecycle")
	defer shutdown()

	for _, name := range shutdownNames {
		createVM(t, host.VM, ref, name)
		editConfig(t, host.VM, name, func(config *vm.Config) { config.Image.Config.User = lifecycleRootUser })
		host.MustRun(t, "vm", "start", name)
		waitProbe(t, host.VM, name, "/tmp/lifecycle-ready", "ready")
	}

	createVM(t, host.VM, ref, "late")
	editConfig(t, host.VM, "late", func(config *vm.Config) { config.Image.Config.User = lifecycleRootUser })

	conn, err := unixpeer.DialContext(t.Context(), filepath.Join(host.Run, "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://daemon/v1/status", nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(conn)

	response, err := http.ReadResponse(reader, request)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()

	stopped := make(chan error, 1)
	go func() { stopped <- host.Manager.Stop(t.Context()) }()

	waitConsoleMarker(t, host.VM, "alpha", "STOP RECEIVED")
	// This connection was admitted before shutdown. Its start races the frozen stop set.
	request, err = http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"http://daemon/v1/vms/late/start",
		strings.NewReader("{}"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := request.Write(conn); err != nil {
		t.Fatal(err)
	}

	response, err = http.ReadResponse(reader, request)
	if err != nil {
		t.Fatal(err)
	}

	body, readErr := io.ReadAll(response.Body)

	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusServiceUnavailable ||
		!strings.Contains(string(body), "daemon is shutting down") {
		t.Fatalf("late start response: status=%d body=%s error=%v", response.StatusCode, body, readErr)
	}

	if err := <-stopped; err != nil {
		t.Fatal(err)
	}

	assertDiskUnlocked(t, host, "late")

	entries, err := daemon.List(t.Context(), vmstore.Store{State: host.State, Run: host.Run, Cache: ""})
	if err != nil {
		t.Fatal(err)
	}

	for _, entry := range entries {
		if entry.State != daemonStopped {
			t.Fatalf("shutdown left a host: %+v", entry)
		}
	}

	for _, name := range shutdownNames {
		assertDiskUnlocked(t, host, name)

		if conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(
			t.Context(),
			"unix",
			filepath.Join(host.Run, "vms", name, "ctl.sock"),
		); err == nil {
			_ = conn.Close()

			t.Fatalf("stopped guest %s retained control listener", name)
		}

		logs := host.MustRun(t, "vm", "logs", name)
		if !strings.Contains(logs, "STOP SIGNAL") {
			t.Fatalf("%s was not stopped gracefully: %s", name, logs)
		}
	}

	host.Start(t)

	times := make([]int64, 0, 2)

	for _, name := range shutdownNames {
		editConfig(t, host.VM, name, func(config *vm.Config) {
			config.Image.Config.Entrypoint = nil
			config.Image.Config.Cmd = nil
		})
		host.MustRun(t, "vm", "start", name)
		record := host.MustRun(t, "vm", "exec", name, "--", "/workload", "read", "/lifecycle-stop")

		fields := strings.Fields(record)
		if len(fields) != 2 || fields[0] != name {
			t.Fatalf("persisted stop marker %s: %q", name, record)
		}

		stopped, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}

		times = append(times, stopped)

		if got := host.MustRun(
			t,
			"vm",
			"exec",
			name,
			"--",
			"/workload",
			"read",
			"/lifecycle-proof",
		); got != "synced-before-crash" {
			t.Fatalf("persisted write %s: %q", name, got)
		}

		logs := host.MustRun(t, "vm", "logs", name)
		for _, recovery := range []string{"recovery required", "recovering journal", "recovery complete"} {
			if strings.Contains(strings.ToLower(logs), recovery) {
				t.Fatalf("unclean shutdown %s: %s", name, logs)
			}
		}
	}

	delta := time.Duration(times[0] - times[1])
	if delta < -time.Second || delta > time.Second {
		t.Fatalf("guest stop delivery was serial: %v (each guest delays exit by 2s)", delta)
	}
}

func waitInventory(t *testing.T, host fixture.NativeUnit, ready func([]daemon.Entry) bool) {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	var (
		entries []daemon.Entry
		err     error
	)
	for time.Now().Before(deadline) {
		entries, _, err = (daemon.Client{Run: host.Run}).List(t.Context())
		if err == nil && ready(entries) {
			return
		}

		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("inventory did not converge: %+v %v", entries, err)
}

func editConfig(t *testing.T, host fixture.VM, name string, edit func(*vm.Config)) {
	t.Helper()

	path := filepath.Join(host.State, "vms", name, "vm.json")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	edit(&config)

	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertDiskUnlocked(t *testing.T, host fixture.NativeUnit, name string) {
	t.Helper()

	store := vmstore.Store{State: host.State, Run: host.Run, Cache: ""}
	lock, err := store.Lock(name)
	if err != nil {
		t.Fatalf("%s retained disk lock: %v", name, err)
	}

	_ = lock.Close()
}

func waitProbe(t *testing.T, host fixture.VM, name, path, want string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	var (
		output string
		err    error
	)
	for time.Now().Before(deadline) {
		output, err = host.Command(t, "vm", "exec", name, "--", "/workload", "read", path)
		if err == nil && output == want {
			return
		}

		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("probe %s: got %q want %q: %v", path, output, want, err)
}

type lingerReport struct {
	Checks []struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Detail string `json:"detail"`
		Hint   string `json:"hint"`
	} `json:"checks"`
}

func TestDoctorLingerJSON(t *testing.T) {
	t.Parallel()

	var report lingerReport
	if err := json.Unmarshal(
		[]byte(
			`{"cli_version":"0.2.0","checks":[`+
				`{"name":"linger","state":"warning","detail":"linger is off","hint":"Run loginctl enable-linger"}]}`,
		),
		&report,
	); err != nil {
		t.Fatal(err)
	}

	if len(report.Checks) != 1 || report.Checks[0].Name != "linger" ||
		report.Checks[0].State != "warning" || report.Checks[0].Detail != "linger is off" ||
		report.Checks[0].Hint != "Run loginctl enable-linger" {
		t.Fatalf("doctor JSON lost linger check: %+v", report)
	}
}

func waitConsoleMarker(t *testing.T, host fixture.VM, name, marker string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(host.State, "vms", name, "console.log"))
		if err == nil && strings.Contains(string(data), marker) {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("guest %s did not reach %s", name, marker)
}
