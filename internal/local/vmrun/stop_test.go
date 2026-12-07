package vmrun

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestStopDuringInitialization(t *testing.T) {
	t.Parallel()

	//nolint:usetesting // macOS Unix sockets require a short path.
	root, err := os.MkdirTemp("/tmp", "sx-stop-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	socket := filepath.Join(root, "agent.sock")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	child := exec.CommandContext(ctx, "/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	state := &hostControl{
		guest:  guestclient.New(socket),
		stop:   make(chan stopRequest),
		status: proto.Status{State: wantStarting},
	}
	initialized := make(chan startup)
	done := make(chan bool, 1)

	store, saved := portStore(t)
	lock, err := store.Lock(portVMName)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	cleared := saved
	cleared.Ports = nil

	go func() {
		reported, _ := superviseHost(ctx, state, child.Process, exited, nil, initialized, io.Discard,
			func() error { return store.SavePorts(portVMName, cleared) })
		done <- reported
	}()

	defer func() { cancel(); <-done }()

	state.stop <- stopRequest{}

	waitHostState(t, state, wantStopping)
	delivered := serveStopReplies(t, socket, false)

	initialized <- startup{Status: proto.Status{State: wantRunning, Workload: wantNoWorkload}}

	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("pending stop was not delivered after initialization")
	}

	waitHostState(t, state, wantStopping)
	wantSavedPorts(t, store, saved.Ports)
}

func waitHostState(t *testing.T, state *hostControl, want string) {
	t.Helper()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		state.mu.Lock()
		got := state.status.State
		state.mu.Unlock()

		if got == want {
			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatalf("host did not reach %s", want)
}

func serveStopReplies(t *testing.T, socket string, rejectFirst bool) <-chan int {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { listener.Close() })

	delivered := make(chan int, 4)

	var count atomic.Int32

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}

			var (
				hello   guestapi.Hello
				request guestapi.Request
			)
			if guestapi.ReadFrame(conn, &hello) != nil || guestapi.ReadFrame(conn, &request) != nil {
				conn.Close()
				continue
			}

			attempt := int(count.Add(1))

			response := guestapi.Response{ID: request.ID, Result: []byte(`{"accepted":true}`)}
			if rejectFirst && attempt == 1 {
				response.Result = nil
				response.Error = &guestapi.ResponseError{Code: "unavailable", Message: "try stop again"}
			}

			_ = guestapi.WriteFrame(conn, response)
			conn.Close()

			delivered <- attempt
		}
	}()

	return delivered
}

func TestStopFailureAllowsRetry(t *testing.T) {
	t.Parallel()

	//nolint:usetesting // macOS Unix sockets require a short path.
	root, err := os.MkdirTemp("/tmp", "sx-retry-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	socket := filepath.Join(root, "agent.sock")
	delivered := serveStopReplies(t, socket, true)
	ctx, cancel := context.WithCancel(t.Context())

	child := exec.CommandContext(ctx, "/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	state := &hostControl{guest: guestclient.New(socket), stop: make(chan stopRequest)}
	initialized := make(chan startup)
	done := make(chan struct{})

	go func() {
		_, _ = superviseHost(ctx, state, child.Process, exited, nil, initialized, io.Discard, nil)

		close(done)
	}()

	defer func() { cancel(); <-done }()

	initialized <- startup{Status: proto.Status{State: wantRunning, Workload: wantNoWorkload}}

	reply := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/stop", nil)
	responded := make(chan struct{})

	go func() { state.ServeHTTP(reply, request); close(responded) }()

	select {
	case <-responded:
	case <-time.After(time.Second):
		t.Fatal("stop failure was not propagated")
	}

	if reply.Code != http.StatusBadGateway || !strings.Contains(reply.Body.String(), "try stop again") {
		t.Fatalf("stop response=%d %s", reply.Code, reply.Body.String())
	}

	failed := make(chan error, 1)

	waitHostState(t, state, wantRunning)

	state.stop <- stopRequest{failed: failed}

	for want := 1; want <= 2; want++ {
		select {
		case got := <-delivered:
			if got != want {
				t.Fatalf("attempt=%d want=%d", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("stop retry wedged")
		}
	}

	waitHostState(t, state, wantStopping)
}

func TestForceDuringBootSuppressesLateStartup(t *testing.T) {
	t.Parallel()

	child := exec.CommandContext(t.Context(), "/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	state := &hostControl{stop: make(chan stopRequest), status: proto.Status{State: wantStarting}}
	initialized := make(chan startup)
	exited := make(chan error)
	ready := startupWrites{written: make(chan struct{}, 4)}
	done := make(chan bool, 1)

	go func() {
		reported, _ := superviseHost(t.Context(), state, child.Process, exited, nil, initialized, ready, nil)
		done <- reported
	}()

	state.stop <- stopRequest{force: true}

	waitHostState(t, state, wantStopping)

	initialized <- startup{Status: proto.Status{State: wantRunning, Workload: wantNoWorkload}}

	state.stop <- stopRequest{force: true} // Barrier after the late initialization event.

	select {
	case <-ready.written:
		t.Fatal("force stop published startup success")
	default:
	}

	exited <- child.Wait()

	if <-done {
		t.Fatal("forced boot reported startup")
	}
}

type startupWrites struct{ written chan struct{} }

func (w startupWrites) Write(data []byte) (int, error) {
	w.written <- struct{}{}
	return len(data), nil
}

func TestStartupReturnsWhileAcknowledgedStopTimesOut(t *testing.T) {
	t.Parallel()

	//nolint:usetesting // macOS Unix sockets require a short path.
	root, err := os.MkdirTemp("/tmp", "sx-stop-start-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	socket := filepath.Join(root, "agent.sock")
	delivered := serveStopReplies(t, socket, false)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	child := exec.CommandContext(ctx, "/bin/sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}

	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()

	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()

	state := &hostControl{
		guest: guestclient.New(socket), stop: make(chan stopRequest),
		status: proto.Status{State: wantStarting},
	}
	initialized := make(chan startup)
	done := make(chan struct{})

	go func() {
		_, _ = superviseHost(ctx, state, child.Process, exited, nil, initialized, writer, nil)

		close(done)
	}()

	defer func() { cancel(); <-done }()

	started := make(chan startup, 1)

	go func() {
		status, startErr := awaitStartup(reader, func() bool { return true })

		reply := startup{Status: status}
		if startErr != nil {
			reply.Error = startErr.Error()
		}

		started <- reply
	}()

	response := httptest.NewRecorder()
	responded := make(chan struct{})

	go func() {
		state.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/stop", nil))
		close(responded)
	}()

	waitHostState(t, state, wantStopping)

	initialized <- startup{Status: proto.Status{State: wantRunning, Workload: wantNoWorkload}}

	select {
	case <-delivered:
	case <-time.After(time.Second):
		t.Fatal("guest did not acknowledge stop")
	}

	select {
	case <-responded:
	case <-time.After(35 * time.Second):
		t.Fatal("stop handler did not time out")
	}

	if response.Code != http.StatusGatewayTimeout {
		t.Fatalf("stop response=%d %s", response.Code, response.Body.String())
	}

	select {
	case <-done:
		t.Fatal("child exited before stop timeout")
	default:
	}

	select {
	case reply := <-started:
		if reply.Error == "" || reply.Status.State != wantStopping {
			t.Fatalf("startup result=%+v", reply)
		}
	default:
		t.Fatal("start caller still blocked after acknowledged stop timed out")
	}
}
