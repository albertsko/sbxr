package daemon

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const shellTestBoot = "shell-test-boot"

func shellListener(t *testing.T, path string) *net.UnixListener {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	return listener
}

func acceptShellConn(t *testing.T, listener *net.UnixListener) *net.UnixConn {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	return conn
}

func openTestShell(t *testing.T) (*shellSession, *net.UnixListener, guestapi.Hello) {
	t.Helper()
	service := newUnservedTestDaemon(t)
	actor := &host{
		daemon: service, name: testHostName, lifecycle: api.HostStateRunning,
		vm:      state.VM{Generation: 1, DesiredRunning: true, GuestBootID: shellTestBoot},
		control: bootControl{BootID: shellTestBoot},
	}
	service.hosts[testHostName] = actor
	actor.ready.Store(true)
	listener := shellListener(t, actor.agentSocket())
	peer := shellPeer{uid: service.ownerUID, pid: os.Getpid()}

	session, err := actor.openShell(t.Context(), peer, guestapi.ShellResize{Rows: 24, Columns: 80})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(session.close)

	var hello guestapi.Hello
	if err := guestapi.ReadFrame(acceptShellConn(t, listener), &hello); err != nil {
		t.Fatal(err)
	}

	if hello.Stream != guestapi.StreamShell || hello.Shell == nil || hello.Shell.SessionID == session.capability {
		t.Fatal("primary stream did not open with a separate guest session identifier")
	}

	return session, listener, hello
}

func TestShellResizeTeardown(t *testing.T) {
	t.Parallel()
	session, listener, primary := openTestShell(t)
	params := api.HostShellResizeRequest{Capability: session.capability, Rows: 35, Columns: 132}
	service := session.actor.daemon

	done := make(chan error, 1)
	go func() { done <- service.resizeShell(t.Context(), session.peer, params) }()

	conn := acceptShellConn(t, listener)

	var hello guestapi.Hello
	if err := guestapi.ReadFrame(conn, &hello); err != nil {
		t.Fatal(err)
	}

	var size guestapi.ShellResize
	if err := guestapi.ReadFrame(conn, &size); err != nil {
		t.Fatal(err)
	}

	if hello.Stream != guestapi.StreamShellResize || hello.Shell == nil || hello.Shell.SessionID != primary.Shell.SessionID ||
		size.Rows != params.Rows || size.Columns != params.Columns {
		t.Fatal("resize was not bound to the original guest session and requested dimensions")
	}

	session.close()

	if err := <-done; !errors.Is(err, errShellExpired) {
		t.Fatalf("in-flight resize on teardown: %v", err)
	}

	if err := service.resizeShell(t.Context(), session.peer, params); !errors.Is(err, errShellExpired) || len(service.shells) != 0 {
		t.Fatalf("resize after teardown: %v", err)
	}
}

func TestShellResizeRejectsBeforeGuestOrWake(t *testing.T) {
	t.Parallel()
	session, listener, _ := openTestShell(t)
	actor := session.actor
	params := api.HostShellResizeRequest{Capability: session.capability, Rows: 1, Columns: 1}

	for _, invalid := range []api.HostShellResizeRequest{
		{Rows: 1, Columns: 1},
		{Capability: strings.Repeat("x", 129), Rows: 1, Columns: 1},
		{Capability: session.capability, Rows: 1},
		{Capability: session.capability, Columns: 1},
	} {
		err := actor.daemon.resizeShell(t.Context(), session.peer, invalid)
		if rpcError(err).Code != jsonrpc.ErrorInvalidParams {
			t.Fatalf("malformed resize: %v", err)
		}
	}

	checkExpired := func(peer shellPeer, request api.HostShellResizeRequest) {
		t.Helper()

		if err := actor.daemon.resizeShell(t.Context(), peer, request); !errors.Is(err, errShellExpired) {
			t.Fatalf("expected static expired-session error, got %v", err)
		}
	}
	unknown := params
	unknown.Capability = "unknown"
	checkExpired(session.peer, unknown)
	checkExpired(shellPeer{uid: session.peer.uid + 1, pid: session.peer.pid}, params)
	checkExpired(shellPeer{uid: session.peer.uid, pid: session.peer.pid + 1}, params)

	actor.vm.Generation++

	checkExpired(session.peer, params)

	actor.vm.Generation--
	actor.vm.GuestBootID = "replaced"

	checkExpired(session.peer, params)

	actor.vm.GuestBootID = shellTestBoot
	actor.lifecycle = api.HostStateStopped
	actor.vm.DesiredRunning = false

	checkExpired(session.peer, params)

	if actor.transition.Load() != 0 || actor.vm.DesiredRunning || actor.admission.demand != nil {
		t.Fatal("resize created demand or started a wake")
	}

	if err := listener.SetDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if conn, err := listener.AcceptUnix(); !errors.Is(err, os.ErrDeadlineExceeded) {
		if conn != nil {
			_ = conn.Close()
		}

		t.Fatalf("rejected resize reached guest: %v", err)
	}
}

func TestShellPeerCredentials(t *testing.T) {
	const env = "SBXR_TEST_SHELL_PEER_SOCKET"
	if path := os.Getenv(env); path != "" {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()

		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Fatal(err)
		}

		return
	}

	t.Parallel()

	service := newUnservedTestDaemon(t)
	listener := shellListener(t, service.SocketPath())

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestShellPeerCredentials$")

	cmd.Env = append(os.Environ(), env+"="+service.SocketPath())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	conn := acceptShellConn(t, listener)

	peer, err := socketPeer(conn)
	if err != nil {
		t.Fatal(err)
	}

	if peer.uid != service.ownerUID || peer.pid != cmd.Process.Pid || peer.pid == os.Getpid() {
		t.Fatalf("peer = %+v, want child %d under owner UID", peer, cmd.Process.Pid)
	}

	_ = conn.Close()

	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
