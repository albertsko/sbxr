package dockerproxy

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Rootful Linux docker-v29.10.1: daemon/info.go, daemon/logdrivers_linux.go and libnetwork/drivers_linux.go.
const pinnedAuxInfo = `{
	"Swarm":{"NodeID":"","NodeAddr":"","LocalNodeState":"inactive",` +
	`"ControlAvailable":false,"Error":"","RemoteManagers":null},
	"Plugins":{"Volume":["local"],"Network":["bridge","host","ipvlan","macvlan","null","overlay"],"Authorization":null,
	"Log":["awslogs","fluentd","gcplogs","gelf","journald","json-file","local","splunk","syslog"]}
}`

func TestAuxiliarySwarmAndRegisteredDrivers(t *testing.T) {
	t.Parallel()

	const inactive = `"inactive"`

	for _, tc := range []struct{ name, from, to, want string }{
		{"default", "", "", ""},
		{"pending", inactive, `"pending"`, auxSwarm},
		{"worker", inactive, `"active"`, auxSwarm},
		{"manager", `"ControlAvailable":false`, `"ControlAvailable":true`, auxSwarm},
		{"locked", inactive, `"locked"`, auxSwarm},
		{"error status", inactive, `"error"`, auxSwarm},
		{"reported error", `"Error":""`, `"Error":"unavailable"`, auxSwarm},
		{"inconsistent node", `"NodeID":""`, `"NodeID":"stale"`, auxSwarm},
		{"absent control flag", `"ControlAvailable":false,`, "", auxUnknown},
		{"unknown status", inactive, `"other"`, auxUnknown},
		{"missing drivers", `"Plugins":`, `"missing":`, auxUnknown},
		{"external network", `"ipvlan"`, `"example-network"`, auxExternal},
		{"external volume", `["local"]`, `["local","example-volume"]`, auxExternal},
		{"external log", `"gelf"`, `"example-log"`, auxExternal},
		{"authorization", `"Authorization":null`, `"Authorization":["example-auth"]`, auxExternal},
		{"empty authorization", `"Authorization":null`, `"Authorization":[]`, ""},
		{"missing authorization", `"Authorization":null,`, "", auxUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			data := strings.Replace(pinnedAuxInfo, tc.from, tc.to, 1)
			if got := auxInfoReason([]byte(data)); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAuxiliaryManagedPluginInventory(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ data, want string }{
		{`[]`, ""},
		{`[{"Enabled":true}]`, auxManaged},
		{`null`, auxUnknown},
		{`[{"Enabled":false}]`, auxUnknown},
		{`[{}]`, auxUnknown},
		{`{}`, auxUnknown},
	} {
		if got := auxPluginReason([]byte(tc.data)); got != tc.want {
			t.Fatalf("plugin list %s: reason = %q, want %q", tc.data, got, tc.want)
		}
	}
}

func TestAuxiliaryDiscoveryTracksCurrentFilesAndSockets(t *testing.T) {
	t.Parallel()

	root := auxiliarySocketDir(t)

	sockets, config, library := filepath.Join(root, "s"), filepath.Join(root, "c"), filepath.Join(root, "l")
	check := func(want string) {
		t.Helper()

		if got := legacyDirectoryReason(t.Context(), sockets, config, library); got != want {
			t.Fatalf("legacy registration = %q, want %q", got, want)
		}
	}
	check("")

	if err := os.MkdirAll(filepath.Join(config, "remote"), 0o700); err != nil {
		t.Fatal(err)
	}

	check("")

	spec := filepath.Join(config, "remote", "remote.spec")
	if err := os.WriteFile(spec, []byte("tcp://192.0.2.1:1234"), 0o600); err != nil {
		t.Fatal(err)
	}

	check(auxLegacy)

	if err := os.Remove(spec); err != nil {
		t.Fatal(err)
	}

	check("")

	if err := os.Mkdir(sockets, 0o700); err != nil {
		t.Fatal(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(sockets, "p.sock"))
	if err != nil {
		t.Fatal(err)
	}

	check(auxLegacy)

	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	check("")
}

func TestAuxiliaryInventoryBounds(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for index := range auxMaxDrivers + 1 {
		if err := os.WriteFile(filepath.Join(root, strconv.Itoa(index)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if got := legacyDirectoryReason(t.Context(), root, root, root); got != auxUnknown {
		t.Fatalf("oversized directory = %q", got)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if got := legacyDirectoryReason(ctx, root, root, root); got != auxUnknown {
		t.Fatalf("canceled directory scan = %q", got)
	}

	resp := new(http.Response)
	resp.StatusCode = http.StatusOK
	resp.ContentLength = -1
	resp.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", auxMaxBody+1)))

	if body := auxResponseBody(resp); body != nil {
		t.Fatalf("accepted oversized unknown-length response (%d bytes)", len(body))
	}
}

func TestAuxiliaryInventoryDeadlineOnUnresponsiveSocket(t *testing.T) {
	t.Parallel()

	root := auxiliarySocketDir(t)

	proxy := new(Proxy)
	proxy.dockerSocket = filepath.Join(root, "engine.sock")
	proxy.transport = proxy.newTransport()
	t.Cleanup(proxy.transport.CloseIdleConnections)

	// A real listening socket with no accepting reader never produces response headers.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", proxy.dockerSocket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	started := time.Now()

	blocked, reason := proxy.auxiliaryInventory(t.Context())
	if !blocked || reason != auxUnknown || time.Since(started) >= time.Second {
		t.Fatalf("stalled engine: blocked=%t reason=%q elapsed=%v", blocked, reason, time.Since(started))
	}
}

func auxiliarySocketDir(t *testing.T) string {
	t.Helper()

	root, err := os.MkdirTemp("", "sbxr-aux-") //nolint:usetesting // t.TempDir can exceed the Unix socket limit.
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	return root
}
