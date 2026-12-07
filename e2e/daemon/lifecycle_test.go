package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/local/daemon"
	"github.com/albertsko/sbxr/internal/vm"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

//nolint:paralleltest // Hold live shell and Docker streams through one native daemon crash.
func TestDaemonCrashSurvival(t *testing.T) {
	host := fixture.NewNativeUnit(t)

	ref, shutdown := fixture.UpstreamImage(t, "SBXR_E2E_DOCKER", func(config *v1.Config) {
		config.Entrypoint = []string{"/bin/sh", "-c"}
		config.Cmd = []string{`set -e
cat > /server <<'SCRIPT'
#!/bin/sh
read -r request
while IFS= read -r header; do
 test "$header" = "$(printf '\r')" && break
done
case "$request" in
 *'/health '*) printf 'HTTP/1.1 200 OK\r\nContent-Length: 7\r\nConnection: close\r\n\r\nhealthy'; exit ;;
esac
printf active > /tmp/build-active
while ! test -f /tmp/build-release; do sleep 0.1; done
printf 'HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nbuilt'
SCRIPT
chmod +x /server
nc -ll -p 8080 -e /server &
exec dockerd --host=unix:///var/run/docker.sock --storage-driver=vfs --iptables=false --ip6tables=false --bridge=none`}
	})
	defer shutdown()

	host.MustRun(t, "vm", "create", "crash", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	host.StopOnCleanup(t, "crash")

	secret := "synthetic-lifecycle-token"
	host.MustRun(t, "vm", "cred", "add", "crash", "--host", "httpbingo.org", "--secret", secret)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	editConfig(t, host.VM, "crash", func(config *vm.Config) {
		config.Ports = []vm.Port{{HostAddr: "127.0.0.1", HostPort: uint16(port), GuestPort: 8080, Proto: "tcp"}}
	})
	host.MustRun(t, "vm", "start", "crash")
	socket := fixture.DockerSocket(host.VM, "crash")
	fixture.WaitDocker(t, host.VM, "crash", socket)
	assertPublished(t, port)
	identity := hostIdentity(t, host, "crash")
	child := childIdentity(t, identity)

	ca := host.MustRun(t, "vm", "exec", "crash", "--", "cat", "/run/sbxr/ca.pem")
	if !strings.Contains(ca, "BEGIN CERTIFICATE") {
		t.Fatalf("missing boot CA: %s", ca)
	}

	shellContext, cancelShell := context.WithTimeout(t.Context(), time.Minute)
	defer cancelShell()

	shell := exec.CommandContext(shellContext, host.Binary, "vm", "shell", "crash")
	shell.Env = host.Env

	input, err := shell.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	output, err := shell.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	var diagnostic bytes.Buffer

	shell.Stderr = &diagnostic
	if err := shell.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = input.Close(); _ = shell.Process.Kill() })

	if _, err := io.WriteString(input, "printf 'before-crash\\n'\n"); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(output)
	if got, err := reader.ReadString('\n'); err != nil || got != "before-crash\n" {
		t.Fatalf("shell barrier: %q %v", got, err)
	}

	build := t.TempDir()

	base := os.Getenv("SBXR_E2E_ALPINE")
	if base == "" {
		t.Fatal("SBXR_E2E_ALPINE is required")
	}

	dockerfile := "FROM " + base + "\nRUN wget -qO /built http://127.0.0.1:8080/cgi-bin/barrier\n"
	if err := os.WriteFile(filepath.Join(build, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	built := make(chan struct {
		output string
		err    error
	}, 1)
	go func() {
		output, err := fixture.DockerCommand(t, socket, nil, "build", "--network=host", "-t", "crash-build", build)
		built <- struct {
			output string
			err    error
		}{output, err}
	}()

	waitShellFile(t, host.VM, "crash", "/tmp/build-active", "active")

	daemonBefore, err := host.Manager.Status(t.Context())
	if err != nil || daemonBefore.PID == 0 {
		t.Fatalf("private daemon PID: %+v %v", daemonBefore, err)
	}

	if err := syscall.Kill(daemonBefore.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(input, "printf 'after-crash\\n'\nexit\n"); err != nil {
		t.Fatal(err)
	}

	_ = input.Close()

	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "after-crash\n" {
		t.Fatalf("shell after daemon crash: %q %v", rest, err)
	}

	if err := shell.Wait(); err != nil {
		t.Fatalf("shell ended: %v %s", err, diagnostic.String())
	}

	host.MustRun(t, "vm", "exec", "crash", "--", "touch", "/tmp/build-release")

	result := <-built
	if result.err != nil {
		t.Fatalf("active Docker build after daemon crash: %v %s", result.err, result.output)
	}

	if got := fixture.MustDocker(
		t,
		socket,
		nil,
		"run",
		"--rm",
		"--network=none",
		"crash-build",
		"cat",
		"/built",
	); got != "built" {
		t.Fatalf("build bytes: %q", got)
	}

	assertPublished(t, port)
	host.Wait(t, "0.2.0")

	daemonAfter, err := host.Manager.Status(t.Context())
	if err != nil || daemonAfter.PID == daemonBefore.PID || daemonAfter.PID == 0 {
		t.Fatalf("native daemon was not restarted: %+v %v", daemonAfter, err)
	}

	if got := hostIdentity(t, host, "crash"); got != identity {
		t.Fatalf("host changed: %+v -> %+v", identity, got)
	}

	if got := childIdentity(t, identity); got != child {
		t.Fatalf("child changed: %+v -> %+v", child, got)
	}

	if got := host.MustRun(t, "vm", "exec", "crash", "--", "cat", "/run/sbxr/ca.pem"); got != ca {
		t.Fatal("daemon crash changed guest public CA")
	}

	waitInventory(
		t,
		host,
		func(entries []daemon.Entry) bool { return len(entries) == 1 && entries[0].State == daemonRunning },
	)
	host.Upgrade(t)
	host.MustRun(t, "vm", "ls")
	host.Wait(t, "0.2.1")
	assertPublished(t, port)

	if got := host.MustRun(t, "vm", "exec", "crash", "--", "cat", "/run/sbxr/ca.pem"); got != ca {
		t.Fatal("upgrade changed guest public CA")
	}

	if got := hostIdentity(t, host, "crash"); got != identity {
		t.Fatal("upgrade replaced VM host")
	}

	if got := childIdentity(t, identity); got != child {
		t.Fatal("upgrade replaced VM child")
	}

	host.MustRun(t, "vm", "stop", "crash")
	host.MustRun(t, "vm", "start", "crash")

	if got := host.MustRun(t, "vm", "exec", "crash", "--", "cat", "/run/sbxr/ca.pem"); got == ca || got == "" {
		t.Fatal("VM restart did not rotate public CA")
	}
}

//nolint:paralleltest // Kill only the owned host after its native child is running.
func TestVMHostDeath(t *testing.T) {
	host := fixture.NewNativeUnit(t)

	ref, shutdown := fixture.WorkloadImage(t, "lifecycle")
	defer shutdown()

	createVM(t, host.VM, ref, "death")
	editConfig(t, host.VM, "death", func(config *vm.Config) { config.Image.Config.User = "0:0" })
	host.MustRun(t, "vm", "start", "death")
	waitProbe(t, host.VM, "death", "/lifecycle-write", "busy")
	identity := hostIdentity(t, host, "death")

	child := childIdentity(t, identity)
	if !strings.Contains(identity.Record, "__vm-host") {
		t.Fatalf("wrong kill target: %+v", identity)
	}

	if got := processRecord(t, identity.PID); got != identity {
		t.Fatal("host identity changed before signal")
	}

	if err := syscall.Kill(identity.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		output, err := exec.CommandContext(t.Context(), "ps", "-p", strconv.Itoa(child.PID), "-o", "lstart=,command=").
			Output()
		if err != nil || string(output) != child.Record {
			break
		}

		time.Sleep(25 * time.Millisecond)
	}

	if output, err := exec.CommandContext(t.Context(), "ps", "-p", strconv.Itoa(child.PID), "-o", "lstart=,command=").
		Output(); err == nil &&
		string(output) == child.Record {
		t.Fatal("native VM child survived owned host death")
	}

	waitInventory(
		t,
		host,
		func(entries []daemon.Entry) bool { return len(entries) == 1 && entries[0].State == daemonStopped },
	)
	assertDiskUnlocked(t, host, "death")
	host.Stop(t)

	if output := host.MustRun(t, "env", "death"); !strings.HasPrefix(output, "export DOCKER_HOST=") {
		t.Fatalf("offline env: %q", output)
	}

	if logs := host.MustRun(t, "vm", "logs", "death"); !strings.Contains(logs, "READY") {
		t.Fatalf("offline logs: %s", logs)
	}

	host.Start(t)
	editConfig(t, host.VM, "death", func(config *vm.Config) {
		config.Image.Config.Entrypoint = nil
		config.Image.Config.Cmd = nil
	})
	host.MustRun(t, "vm", "start", "death")

	if got := host.MustRun(t, "vm", "exec", "death", "--", "/workload", "read", "/lifecycle-write"); got != "busy" {
		t.Fatalf("disk after host death: %q", got)
	}
}

func waitShellFile(t *testing.T, host fixture.VM, name, path, want string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		output, err := host.Command(t, "vm", "exec", name, "--", "cat", path)
		if err == nil && output == want {
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("guest barrier %s did not become %q", path, want)
}

func assertPublished(t *testing.T, port int) {
	t.Helper()

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()

	request, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"http://127.0.0.1:"+strconv.Itoa(port)+"/health",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || string(data) != "healthy" {
		t.Fatalf("published port: status=%d body=%q error=%v", response.StatusCode, data, err)
	}
}

//nolint:paralleltest // Crash the native daemon while its admitted VM start awaits readiness.
func TestDaemonCrashPendingStart(t *testing.T) {
	host := fixture.NewNativeUnit(t)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	createVM(t, host.VM, ref, "pending")

	started := make(chan error, 1)

	go func() { _, err := host.Command(t, "vm", "start", "pending"); started <- err }()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := fixture.WaitForControl(ctx, filepath.Join(host.Run, "vms", "pending", "ctl.sock")); err != nil {
		t.Fatal(err)
	}

	identity := hostIdentity(t, host, "pending")
	if err := syscall.Kill(identity.PID, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	defer func() { _ = syscall.Kill(identity.PID, syscall.SIGCONT) }()

	unit, err := host.Manager.Status(t.Context())
	if err != nil || unit.PID == 0 {
		t.Fatalf("owned daemon: %+v %v", unit, err)
	}

	if err := syscall.Kill(unit.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(identity.PID, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	// An interrupted start may report ambiguity. The successfully booted host must survive it.
	<-started
	host.Wait(t, "0.2.0")
	waitInventory(
		t,
		host,
		func(entries []daemon.Entry) bool { return len(entries) == 1 && entries[0].State == daemonRunning },
	)

	if got := hostIdentity(t, host, "pending"); got != identity {
		t.Fatalf("pending host replaced after daemon crash: %+v -> %+v", identity, got)
	}

	host.MustRun(t, "vm", "exec", "pending", "--", "/workload", "process")
}
