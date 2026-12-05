package dockerproxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestGuestKeepAliveActivityFollowsRequests(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	o.feedState(true)
	initial := o.finishInventory(o.snapshot())
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := uint32(0)
		if r.Method == http.MethodPost {
			want = 1
		}

		if got := o.snapshot().Counts.Connections; got != want {
			t.Errorf("while forwarding %s %s: active=%d, want %d", r.Method, r.URL.Path, got, want)
		}

		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(engine.Close)

	target, err := url.Parse(engine.URL)
	if err != nil {
		t.Fatal(err)
	}

	proxy := &Proxy{
		activity: o,
		reverse:  &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }},
	}
	closed := make(chan struct{})
	server := httptest.NewUnstartedServer(proxy)
	server.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		o.connection(conn, state)

		if state == http.StateClosed {
			close(closed)
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	reader := bufio.NewReader(conn)
	request := func(method, path string, status int) {
		t.Helper()

		if _, err := fmt.Fprintf(
			conn,
			"%s %s HTTP/1.1\r\nHost: docker\r\nX-Sbxr-Internal-Probe: true\r\nContent-Length: 0\r\n\r\n",
			method,
			path,
		); err != nil {
			t.Fatal(err)
		}

		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()

		if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, read error %v", method, path, resp.StatusCode, err)
		}
	}

	prepare := func(a guestapi.GuestActivity) guestapi.ProxyGateRequest {
		t.Helper()

		fence := guestapi.ProxyGateRequest{
			Method:        guestapi.MethodPrepareIdleStop,
			Fence:         strings.Repeat("a", 64),
			ObserverEpoch: a.ObserverEpoch,
			Sequence:      a.Sequence,
		}
		if !provePreparation(o, fence) {
			t.Fatalf("idle socket prevented fence preparation: %+v", a)
		}

		fence.Method = guestapi.MethodCommitIdleStop

		return fence
	}

	request(http.MethodGet, "/version", http.StatusNoContent)

	fence := prepare(initial)

	request(http.MethodGet, "/v1.55/info", http.StatusNoContent)
	request(http.MethodGet, "/_ping", http.StatusNoContent)

	if got := o.snapshot(); got.Sequence != initial.Sequence || got.Counts.Connections != 0 ||
		o.acceptedConnections() != 1 {
		t.Fatalf("metadata polling on the same connection changed idle evidence: %+v", got)
	}

	request(http.MethodPost, "/images/create?fromImage=local", http.StatusNoContent)

	after := o.finishInventory(o.snapshot())
	if !after.Complete || after.Sequence != initial.Sequence+2 || after.Counts.Connections != 0 ||
		o.acceptedConnections() != 1 ||
		o.transition(fence, initial) {
		t.Fatalf("completed pull on reused socket did not invalidate old evidence: %+v", after)
	}

	fence = prepare(after)

	request(http.MethodGet, "/version", http.StatusNoContent)

	inspect := fence

	inspect.Method = guestapi.ProxyInspectCommit
	if !o.recordProof(inspect, o.finishInventory(o.snapshot())) || !o.transition(fence, after) {
		t.Fatal("metadata invalidated prepared fence")
	}

	request(http.MethodGet, "/version", http.StatusServiceUnavailable)

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("server did not observe socket closure")
	}

	if o.acceptedConnections() != 0 || o.snapshot().Sequence != after.Sequence {
		t.Fatal("socket closure changed quiet evidence or leaked diagnostics count")
	}
}

func TestPrivateProbeDoesNotEnterPublicRequestAccounting(t *testing.T) {
	t.Parallel()

	// A public /events request is a live stream; private finite inventory uses the engine transport directly.
	proxy := observationTestProxy(t, map[string]string{dockerEventsPath: ""})
	before := proxy.activity.snapshot()

	for range 3 {
		response, err := proxy.internalGet(t.Context(), dockerEventsPath, url.Values{"until": {"1"}})
		if err != nil {
			t.Fatal(err)
		}

		if err := response.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}

	if after := proxy.activity.snapshot(); after.Sequence != before.Sequence || after.Counts != before.Counts ||
		proxy.activity.acceptedConnections() != 0 {
		t.Fatalf("private engine transport changed public accounting: before=%+v after=%+v", before, after)
	}
}
