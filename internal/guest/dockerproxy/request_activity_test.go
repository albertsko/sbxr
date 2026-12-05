package dockerproxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestEngineRequestClasses(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		method, path string
		class        requestClass
	}{
		{http.MethodHead, "/v1.55/_ping", requestMetadata},
		{http.MethodGet, "/v1.55/images/local/repo:tag/json", requestMetadata},
		{http.MethodPost, "/v1.55/images/create?fromImage=local&tag=latest", requestBound},
		{http.MethodPost, "/images/create?fromSrc=-&repo=local", requestBound},
		{http.MethodPost, "/images/registry:5000/org/image/push", requestBound},
		{http.MethodDelete, "/images/org/image:latest", requestBound},
		{http.MethodPost, "/networks/create", requestEngineObserved},
		{http.MethodPost, "/networks/net/connect", requestEngineObserved},
		{http.MethodDelete, "/networks/net", requestEngineObserved},
		{http.MethodDelete, "/volumes/vol", requestEngineObserved},
		{http.MethodGet, "/networks/", requestMetadata},
		{http.MethodPost, "/swarm/join", requestEngineObserved},
		{http.MethodPost, "/plugins/example/enable", requestEngineObserved},
		{http.MethodDelete, "/containers/c/checkpoints/one", requestBound},
		{http.MethodDelete, "/containers/c", requestEngineObserved},
		{http.MethodPost, "/containers/abc/start", requestEngineObserved},
		{http.MethodPost, "/exec/abc/start", requestEngineObserved},
		{http.MethodPost, "/build", requestEngineObserved},
		{http.MethodPost, "/grpc", requestEngineObserved},
		{http.MethodPost, "/containers/abc/new-verb", requestUnknown},
		{http.MethodPost, "/images/local/push/future", requestUnknown},
		{http.MethodPatch, "/networks/create", requestUnknown},
		{http.MethodGet, "/v1.55/containers/abc/%6asons", requestUnknown},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		if got := classifyRequest(req); got != tc.class {
			t.Errorf("%s %s: class %d, want %d", tc.method, tc.path, got, tc.class)
		}
	}
}

func TestUpgradeUsesRegisteredTransport(t *testing.T) {
	t.Parallel()

	const (
		h2c = "h2c"
		tcp = "tcp"
	)

	for _, tc := range []struct {
		method, path, upgrade string
		want                  requestClass
	}{
		{http.MethodPost, "/session", h2c, requestEngineObserved},
		{http.MethodGet, "/containers/id/attach/ws", "websocket", requestBound},
		{http.MethodPost, "/exec/id/start", tcp, requestEngineObserved},
		{http.MethodPost, "/grpc", tcp, requestUnknown},
		{http.MethodOptions, "/future", h2c, requestUnknown},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		req.Header.Set("Connection", "upgrade")
		req.Header.Set("Upgrade", tc.upgrade)

		if got := classifyRequest(req); got != tc.want {
			t.Errorf("%s upgrade %s: class %d, want %d", tc.path, tc.upgrade, got, tc.want)
		}
	}
}

func TestOverlappingRequestsResetQuietEvidence(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	o.feedState(true)
	start := o.finishInventory(o.snapshot())

	fence := guestapi.ProxyGateRequest{
		Method:        guestapi.MethodPrepareIdleStop,
		Fence:         strings.Repeat("a", 64),
		ObserverEpoch: start.ObserverEpoch,
		Sequence:      start.Sequence,
	}
	if !provePreparation(o, fence) {
		t.Fatal("could not prepare initial fence")
	}

	first, _ := o.beginRequest(requestUnknown)
	second, _ := o.beginRequest(requestUnknown)
	pull, _ := o.beginRequest(requestBound)

	first()

	if got := o.finishInventory(o.snapshot()); got.Complete || got.Counts.Connections == 0 {
		t.Fatalf("first release cleared overlapping unknown request: %+v", got)
	}

	second()

	if got := o.finishInventory(o.snapshot()); !got.Complete || got.Counts.Connections == 0 {
		t.Fatalf("pull should remain active with complete evidence: %+v", got)
	}

	pull()

	got := o.finishInventory(o.snapshot())
	if !got.Complete || got.Counts != (guestapi.GuestCounts{}) || got.Sequence != start.Sequence+6 {
		t.Fatalf("last release did not establish a new quiet identity: %+v", got)
	}

	fence.Method = guestapi.MethodCommitIdleStop
	if o.transition(fence, start) {
		t.Fatal("request on an existing connection did not invalidate the old fence")
	}
}
