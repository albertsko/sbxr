package secretstore

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

const testNamespace = "dev.sbxr.test"

func TestEncryptedSessionRoundTrip(t *testing.T) {
	t.Parallel()

	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	value := []byte("secret value")

	encoded, err := encryptSecret("/session/test", key, value)
	if err != nil {
		t.Fatal(err)
	}

	decoded, err := decryptSecret(key, encoded.Parameters, encoded.Value)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(decoded, value) {
		t.Fatalf("decryptSecret() = %q, want %q", decoded, value)
	}
}

func TestStoreUnavailableSession(t *testing.T) {
	t.Setenv(
		"DBUS_SESSION_BUS_ADDRESS",
		"unix:path="+filepath.Join(t.TempDir(), "missing-session-bus"),
	)

	_, err := Open(t.Context(), Options{
		Namespace: testNamespace,
		Timeout:   100 * time.Millisecond,
	})
	if failureCode(err) != "unavailable" && failureCode(err) != "timeout" {
		t.Fatalf("Open() code = %q, want unavailable or timeout", failureCode(err))
	}
}

func TestStoreConnectionHardDeadline(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "stalled-bus")

	listener, err := new(net.ListenConfig).Listen(t.Context(), "unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})

	accepted := make(chan net.Conn, 1)

	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- connection
		}
	}()

	t.Cleanup(func() {
		select {
		case connection := <-accepted:
			if err := connection.Close(); err != nil {
				t.Error(err)
			}
		default:
		}
	})

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+socketPath)

	started := time.Now()

	_, err = Open(t.Context(), Options{
		Namespace: testNamespace,
		Timeout:   100 * time.Millisecond,
	})
	if failureCode(err) != "timeout" {
		t.Fatalf("Open() code = %q, want timeout", failureCode(err))
	}

	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("Open() took %s, want at most 1s", elapsed)
	}
}

func TestStoreRealGnomeKeyring(t *testing.T) {
	requireBinary(t, "dbus-daemon")
	requireBinary(t, "gnome-keyring-daemon")
	requireBinary(t, "dbus-monitor")

	address := startPrivateBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", address)
	startGnomeKeyring(t)

	monitor := startMonitor(t)

	connection, err := dbus.ConnectSessionBus(dbus.WithContext(t.Context()))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	})
	collection := ensureDefaultCollection(t, connection)

	namespace := testNamespace
	service := namespace + ".ca"
	account := "host-1"

	store, err := Open(t.Context(), Options{
		Namespace: namespace,
		Timeout:   2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})

	value := []byte("real secret service value")
	if err := store.Create(t.Context(), service, account, value); err != nil {
		t.Fatal(err)
	}

	if err := store.Create(t.Context(), service, account, value); failureCode(err) != "exists" {
		t.Fatalf("duplicate Create() code = %q, want exists", failureCode(err))
	}

	got, err := store.Read(t.Context(), service, account)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(got, value) {
		t.Fatalf("Read() = %q, want %q", got, value)
	}

	if err := store.Check(t.Context(), service, account); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), service, "missing"); failureCode(err) != "missing" {
		t.Fatalf("missing Read() code = %q, want missing", failureCode(err))
	}

	if err := store.Delete(t.Context(), service, account); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), service, account); failureCode(err) != "missing" {
		t.Fatalf("deleted Read() code = %q, want missing", failureCode(err))
	}

	if err := store.Create(t.Context(), service, account, value); err != nil {
		t.Fatal(err)
	}

	call := connection.Object(serviceName, servicePath).CallWithContext(
		t.Context(),
		serviceInterface+".Lock",
		0,
		[]dbus.ObjectPath{collection},
	)

	var (
		locked []dbus.ObjectPath
		prompt dbus.ObjectPath
	)
	if err := call.Store(&locked, &prompt); err != nil {
		t.Fatal(err)
	}

	if prompt != noPromptPath || !slices.Contains(locked, collection) {
		t.Fatalf("test setup Lock() returned locked=%v prompt=%q", locked, prompt)
	}

	if _, err := store.Read(t.Context(), service, account); failureCode(err) != "locked" {
		t.Fatalf("locked Read() code = %q, want locked", failureCode(err))
	}

	output := stopMonitor(t, monitor)
	if strings.Contains(output, "member=Unlock") ||
		strings.Contains(output, "member=Prompt") {
		t.Fatalf("secret-store client invoked an interactive method:\n%s", output)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := store.Read(t.Context(), service, account); failureCode(err) != "closed" {
		t.Fatalf("Read() after Close() code = %q, want closed", failureCode(err))
	}
}

type runningCommand struct {
	command *exec.Cmd
	output  *bytes.Buffer
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()

	written, err := buffer.buffer.Write(data)
	if err != nil {
		return written, fmt.Errorf("buffer daemon output: %w", err)
	}

	return written, nil
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()

	return buffer.buffer.String()
}

func startPrivateBus(t *testing.T) string {
	t.Helper()

	command := exec.CommandContext(
		t.Context(),
		"dbus-daemon",
		"--session",
		"--nofork",
		"--nopidfile",
		"--print-address=1",
	)

	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer

	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	registerProcessCleanup(t, command)

	address := make(chan string, 1)
	readErr := make(chan error, 1)

	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			readErr <- err
			return
		}

		address <- strings.TrimSpace(line)
	}()

	select {
	case value := <-address:
		return value
	case err := <-readErr:
		t.Fatalf("read private D-Bus address: %v\n%s", err, stderr.String())
	case <-time.After(3 * time.Second):
		t.Fatalf("private D-Bus did not publish its address\n%s", stderr.String())
	}

	return ""
}

func startGnomeKeyring(t *testing.T) {
	t.Helper()

	root := t.TempDir()
	for _, dir := range []string{
		filepath.Join(root, "data"),
		filepath.Join(root, "runtime"),
		filepath.Join(root, "control"),
	} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	command := exec.CommandContext(
		t.Context(),
		"gnome-keyring-daemon",
		"--foreground",
		"--components=secrets",
		"--control-directory="+filepath.Join(root, "control"),
		"--unlock",
	)
	command.Env = append(
		os.Environ(),
		"HOME="+root,
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "runtime"),
		"GNOME_KEYRING_CONTROL="+filepath.Join(root, "control"),
	)
	command.Stdin = strings.NewReader("sbxr-test-password\n")

	var output lockedBuffer

	command.Stdout = &output

	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	registerProcessCleanup(t, command)

	waitForService(t, output.String)
}

func waitForService(t *testing.T, daemonOutput func() string) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		connection, err := dbus.ConnectSessionBus(dbus.WithContext(t.Context()))
		if err == nil {
			var owner bool

			call := connection.BusObject().CallWithContext(
				t.Context(),
				"org.freedesktop.DBus.NameHasOwner",
				0,
				serviceName,
			)
			storeErr := call.Store(&owner)
			_ = connection.Close()

			if storeErr == nil && owner {
				return
			}
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("gnome-keyring did not own %s\n%s", serviceName, daemonOutput())
}

func ensureDefaultCollection(t *testing.T, connection *dbus.Conn) dbus.ObjectPath {
	t.Helper()

	var existing dbus.ObjectPath

	call := connection.Object(serviceName, servicePath).CallWithContext(
		t.Context(),
		serviceInterface+".ReadAlias",
		0,
		"default",
	)
	if err := call.Store(&existing); err != nil {
		t.Fatal(err)
	}

	if existing != noPromptPath {
		return existing
	}

	properties := map[string]dbus.Variant{
		collectionIface + ".Label": dbus.MakeVariant("sbxr test"),
	}

	var (
		collection dbus.ObjectPath
		prompt     dbus.ObjectPath
	)

	call = connection.Object(serviceName, servicePath).CallWithContext(
		t.Context(),
		serviceInterface+".CreateCollection",
		0,
		properties,
		"default",
	)
	if err := call.Store(&collection, &prompt); err != nil {
		t.Fatal(err)
	}

	if prompt != noPromptPath || collection == noPromptPath {
		t.Fatalf("CreateCollection returned collection=%q prompt=%q", collection, prompt)
	}

	return collection
}

func startMonitor(t *testing.T) runningCommand {
	t.Helper()

	var output bytes.Buffer

	command := exec.CommandContext(
		t.Context(),
		"dbus-monitor",
		"--session",
		"type='method_call',destination='org.freedesktop.secrets'",
	)
	command.Stdout = &output

	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}

	return runningCommand{command: command, output: &output}
}

func stopMonitor(t *testing.T, monitor runningCommand) string {
	t.Helper()

	if err := monitor.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}

	_ = monitor.command.Wait()

	return monitor.output.String()
}

func registerProcessCleanup(t *testing.T, command *exec.Cmd) {
	t.Helper()

	t.Cleanup(func() {
		if err := command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}

		_ = command.Wait()
	})
}

func requireBinary(t *testing.T, name string) {
	t.Helper()

	if _, err := exec.LookPath(name); err != nil {
		t.Fatalf("%s is not installed; the Secret Service job must install it: %v", name, err)
	}
}

func failureCode(err error) string {
	failure, ok := errors.AsType[*Failure](err)
	if !ok {
		return ""
	}

	return failure.Code
}
