package vmrun

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	diagnosticSecretName = "doctor-secret-name"
	diagnosticPending    = "pending"
)

func serveControl(t *testing.T, store vmstore.Store, name string, handler http.Handler) {
	t.Helper()

	listener := versionListener(t, controlPath(store, name))
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: handler}
	serving := make(chan struct{})

	go func() { _ = server.Serve(listener); close(serving) }()

	t.Cleanup(func() { _ = server.Close(); <-serving })
}

func TestDNSDiagnosticsUseLiveState(t *testing.T) {
	t.Parallel()

	t.Run("live host state", func(t *testing.T) {
		t.Parallel()

		var generation atomic.Int32

		control := &hostControl{
			status: proto.Status{State: vmStarting, Workload: diagnosticPending},
			dns: func() network.DNSState {
				return network.DNSState{Mode: "auto", PublicResolver: fmt.Sprint("generation-", generation.Add(1))}
			},
		}
		store := vmstore.Store{Run: shortRunDir(t)}
		serveControl(t, store, "alpha", control)

		for _, want := range []string{"generation-1", "generation-2"} {
			status, version, err := Inspect(t.Context(), store, "alpha")
			if err != nil || version != Version || status.State != vmStarting {
				t.Fatalf("inspect = %+v %q %v", status, version, err)
			}

			if status.DNS == nil || status.DNS.PublicResolver != want {
				t.Fatalf("DNS = %+v, want live %s", status.DNS, want)
			}
		}

		legacy, _, err := StatusVersion(t.Context(), store, "alpha")
		if err != nil || legacy.State != vmStarting {
			t.Fatalf("older consumer status = %+v %v", legacy, err)
		}
	})

	t.Run("older host", func(t *testing.T) {
		t.Parallel()

		store := vmstore.Store{Run: shortRunDir(t)}
		serveControl(t, store, "alpha", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Sbxr-Version", "0.1.9")
			_, _ = fmt.Fprint(w, `{"state":"running","workload":"none"}`)
		}))

		status, version, err := Inspect(t.Context(), store, "alpha")
		if err != nil || version != "0.1.9" || status.State != vmRunning || status.DNS != nil {
			t.Fatalf("older host = %+v %q %v", status, version, err)
		}
	})

	t.Run("hung host", func(t *testing.T) {
		t.Parallel()

		store := vmstore.Store{Run: shortRunDir(t)}
		released := make(chan struct{})

		serveControl(t, store, "alpha", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-released:
			}
		}))
		t.Cleanup(func() { close(released) })

		started := time.Now()

		if _, _, err := Inspect(t.Context(), store, "alpha"); err == nil {
			t.Fatal("hung host returned status")
		}

		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Fatalf("hung host blocked inspection for %s", elapsed)
		}
	})

	t.Run("credentials stay private", func(t *testing.T) {
		t.Parallel()

		cfg := vm.Config{
			Egress: vm.Egress{Mode: "all"},
			DNS:    vm.DNS{Mode: "host", PrivateDomains: []string{"private.example"}},
			Credentials: []vm.Credential{{
				Host: "api.private.example", Header: "Authorization", Secret: diagnosticSecretName,
				Template: "Bearer {secret}",
			}},
		}

		runtime, closeNetwork, err := startNetwork(t.Context(), filepath.Join(t.TempDir(), "state"), cfg)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(closeNetwork)

		control := &hostControl{
			status: proto.Status{State: vmStarting, Workload: diagnosticPending},
			guest:  guestclient.New(filepath.Join(shortRunDir(t), "missing")),
			dns:    runtime.DNSState,
		}
		reply := httptest.NewRecorder()
		control.ServeHTTP(reply, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))

		body := reply.Body.String()
		for _, private := range []string{diagnosticSecretName, "api.private.example", "Bearer"} {
			if strings.Contains(body, private) {
				t.Fatalf("status exposes %q: %s", private, body)
			}
		}

		if !strings.Contains(body, `"private_domains":["private.example"]`) ||
			!strings.Contains(body, `"public_resolver":"host"`) {
			t.Fatalf("status lacks live DNS diagnostics: %s", body)
		}
	})
}

func TestControlStatusWireShape(t *testing.T) {
	t.Parallel()

	control := &hostControl{status: proto.Status{State: vmStarting, Workload: diagnosticPending}}
	reply := httptest.NewRecorder()
	control.ServeHTTP(reply, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/status", nil))

	fields := strings.FieldsFunc(reply.Body.String(), func(r rune) bool { return strings.ContainsRune(`{}",:`, r) })
	if !slices.Contains(fields, "state") || slices.Contains(fields, "dns") || slices.Contains(fields, "Status") {
		t.Fatalf("status without DNS source = %s", reply.Body.String())
	}
}
