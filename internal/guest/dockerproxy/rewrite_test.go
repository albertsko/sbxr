package dockerproxy

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestCreateRoute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		method      string
		path        string
		wantVersion string
		want        bool
	}{
		{name: "unversioned", method: http.MethodPost, path: "/containers/create", wantVersion: "", want: true},
		{name: "versioned", method: http.MethodPost, path: "/v1.51/containers/create", wantVersion: "/v1.51", want: true},
		{name: "large minor", method: http.MethodPost, path: "/v1.999/containers/create", wantVersion: "/v1.999", want: true},
		{name: "wrong method", method: http.MethodGet, path: "/v1.51/containers/create", wantVersion: "", want: false},
		{name: "wrong major", method: http.MethodPost, path: "/v2.0/containers/create", wantVersion: "", want: false},
		{name: "invalid minor", method: http.MethodPost, path: "/v1.x/containers/create", wantVersion: "", want: false},
		{name: "missing minor", method: http.MethodPost, path: "/v1./containers/create", wantVersion: "", want: false},
		{name: "extra segment", method: http.MethodPost, path: "/v1.51/containers/create/more", wantVersion: "", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := new(http.Request)
			request.Method = test.method
			request.URL = &url.URL{Path: test.path} //nolint:exhaustruct // Only Path participates in route matching.

			version, got := createRoute(request)
			if got != test.want || version != test.wantVersion {
				t.Fatalf(
					"createRoute(%s, %s) = (%q, %t), want (%q, %t)",
					test.method,
					test.path,
					version,
					got,
					test.wantVersion,
					test.want,
				)
			}
		})
	}
}

func TestUpgradeRequest(t *testing.T) {
	t.Parallel()

	const upgradeToken = "Upgrade"

	tests := []struct {
		name       string
		connection string
		upgrade    string
		want       bool
	}{
		{name: "upgrade", connection: upgradeToken, upgrade: "h2c", want: true},
		{name: "mixed connection tokens", connection: "keep-alive, " + upgradeToken, upgrade: "tcp", want: true},
		{name: "missing upgrade token", connection: "keep-alive", upgrade: "h2c", want: false},
		{name: "missing protocol", connection: upgradeToken, upgrade: "", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			request := new(http.Request)
			request.Method = http.MethodPost
			request.URL = &url.URL{Path: "/session"} //nolint:exhaustruct // Only Path participates in route matching.
			request.Header = http.Header{
				"Connection": {test.connection},
				"Upgrade":    {test.upgrade},
			}

			if got := isUpgradeRequest(request); got != test.want {
				t.Fatalf("isUpgradeRequest() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestDetachClientCancellation(t *testing.T) {
	t.Parallel()

	serverCtx, cancelServer := context.WithCancel(t.Context())
	clientCtx, cancelClient := context.WithCancel(
		context.WithValue(t.Context(), serverContextKey{}, serverCtx),
	)
	request := httptest.NewRequestWithContext(clientCtx, http.MethodGet, "/events", nil)

	detached, finish := detachClientCancellation(request)
	defer finish()

	cancelClient()

	select {
	case <-detached.Context().Done():
		t.Fatal("client cancellation reached detached Docker request")
	default:
	}

	cancelServer()

	waitCtx, cancelWait := context.WithTimeout(t.Context(), time.Second)
	defer cancelWait()

	select {
	case <-detached.Context().Done():
	case <-waitCtx.Done():
		t.Fatalf("server cancellation did not reach detached Docker request: %v", waitCtx.Err())
	}
}

func TestCreateBodyLimit(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/containers/create",
		strings.NewReader(`{"Image":"too large"}`),
	)
	response := httptest.NewRecorder()
	proxy := &Proxy{maxCreateBody: 2} //nolint:exhaustruct // The body limit rejects before other fields are used.

	proxy.serveCreate(response, request, "")

	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusRequestEntityTooLarge, response.Body)
	}
}

func TestRewriteExplicitBindings(t *testing.T) {
	t.Parallel()

	request := decodeCreate(t, `{
		"Image":"example:test",
		"FutureNumber":900719925474099312345,
		"HostConfig":{
			"PortBindings":{
				"80/tcp":[{"HostIp":"0.0.0.0","HostPort":""}],
				"53/udp":[{"HostIp":"127.0.0.1","HostPort":"5353"}]
			}
		}
	}`)

	wantRequests := []guestapi.PortRequest{
		{Protocol: guestapi.PortProtocolUDP, ContainerPort: 53, RequestedHostPort: 5353},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 80, RequestedHostPort: 0},
	}
	if got := request.portRequests(); !slices.Equal(got, wantRequests) {
		t.Fatalf("port requests = %#v, want %#v", got, wantRequests)
	}

	if len(request.warnings) != 1 || !strings.Contains(request.warnings[0], "0.0.0.0") {
		t.Fatalf("warnings = %#v, want one warning for 0.0.0.0", request.warnings)
	}

	body, err := request.marshal([]guestapi.AdmittedPort{
		{Protocol: guestapi.PortProtocolUDP, ContainerPort: 53, HostPort: 5353},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 80, HostPort: 49152},
	})
	if err != nil {
		t.Fatal(err)
	}

	root := decodeRawObject(t, body)
	if got := string(root["FutureNumber"]); got != "900719925474099312345" {
		t.Fatalf("FutureNumber = %s, want exact large integer", got)
	}

	bindings := decodedPortBindings(t, root)
	assertBinding(t, bindings, "53/udp", "5353")
	assertBinding(t, bindings, "80/tcp", "49152")
}

func TestRewritePublishAllPorts(t *testing.T) {
	t.Parallel()

	request := decodeCreate(t, `{
		"Image":"example:test",
		"ExposedPorts":{"80/tcp":{}},
		"HostConfig":{
			"PublishAllPorts":true,
			"PortBindings":{"53/udp":[{"HostIp":"","HostPort":"5353"}]}
		}
	}`)

	if err := request.expandPublishedPorts([]string{"443/tcp", "53/udp"}); err != nil {
		t.Fatal(err)
	}

	wantRequests := []guestapi.PortRequest{
		{Protocol: guestapi.PortProtocolUDP, ContainerPort: 53, RequestedHostPort: 5353},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 443, RequestedHostPort: 0},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 80, RequestedHostPort: 0},
	}
	if got := request.portRequests(); !slices.Equal(got, wantRequests) {
		t.Fatalf("port requests = %#v, want %#v", got, wantRequests)
	}

	body, err := request.marshal([]guestapi.AdmittedPort{
		{Protocol: guestapi.PortProtocolUDP, ContainerPort: 53, HostPort: 5353},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 443, HostPort: 49153},
		{Protocol: guestapi.PortProtocolTCP, ContainerPort: 80, HostPort: 49154},
	})
	if err != nil {
		t.Fatal(err)
	}

	root := decodeRawObject(t, body)
	host := decodeRawObject(t, root["HostConfig"])

	var publishAll bool
	if err := json.Unmarshal(host["PublishAllPorts"], &publishAll); err != nil {
		t.Fatal(err)
	}

	if publishAll {
		t.Fatal("PublishAllPorts remained true after expansion")
	}

	bindings := decodedPortBindings(t, root)
	assertBinding(t, bindings, "53/udp", "5353")
	assertBinding(t, bindings, "443/tcp", "49153")
	assertBinding(t, bindings, "80/tcp", "49154")
}

func TestRewriteHostIPWarnings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		hostIP      string
		wantWarning bool
	}{
		{name: "empty", hostIP: "", wantWarning: false},
		{name: "IPv4 loopback", hostIP: "127.0.0.2", wantWarning: false},
		{name: "IPv6 loopback", hostIP: "::1", wantWarning: false},
		{name: "IPv4-mapped loopback", hostIP: "::ffff:127.0.0.1", wantWarning: false},
		{name: "IPv4 wildcard", hostIP: "0.0.0.0", wantWarning: true},
		{name: "IPv6 wildcard", hostIP: "::", wantWarning: true},
		{name: "remote address", hostIP: "192.0.2.10", wantWarning: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			body := `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":` +
				string(mustMarshal(test.hostIP)) +
				`,"HostPort":"8080"}]}}}`
			request := decodeCreate(t, body)

			if got := len(request.warnings) > 0; got != test.wantWarning {
				t.Fatalf("warning = %t, want %t: %#v", got, test.wantWarning, request.warnings)
			}
		})
	}
}

func TestRejectAmbiguousOrInvalidBindings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{name: "duplicate HostConfig", body: `{"HostConfig":{},"HostConfig":{}}`},
		{name: "duplicate PortBindings", body: `{"HostConfig":{"PortBindings":{},"PortBindings":{}}}`},
		{name: "duplicate HostIp", body: `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"","HostIp":"127.0.0.1"}]}}}`},
		{name: "host name is not an IP", body: `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"localhost"}]}}}`},
		{name: "invalid host port", body: `{"HostConfig":{"PortBindings":{"80/tcp":[{"HostPort":"70000"}]}}}`},
		{name: "invalid container port", body: `{"HostConfig":{"PortBindings":{"0/tcp":[{}]}}}`},
		{name: "unsupported protocol", body: `{"HostConfig":{"PortBindings":{"80/sctp":[{}]}}}`},
		{name: "binding is not an array", body: `{"HostConfig":{"PortBindings":{"80/tcp":{}}}}`},
		{name: "binding is not an object", body: `{"HostConfig":{"PortBindings":{"80/tcp":[1]}}}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if _, err := decodeCreateRequest([]byte(test.body)); err == nil {
				t.Fatal("decodeCreateRequest succeeded, want error")
			}
		})
	}
}

func TestAddCreateWarnings(t *testing.T) {
	t.Parallel()

	containerID, body, err := addCreateWarnings(
		[]byte(`{"Id":"container-1","Warnings":["engine warning"],"Future":{"ok":true}}`),
		[]string{"sbxr warning", "engine warning"},
	)
	if err != nil {
		t.Fatal(err)
	}

	if containerID != "container-1" {
		t.Fatalf("container ID = %q, want container-1", containerID)
	}

	response := decodeRawObject(t, body)

	var warnings []string
	if err := json.Unmarshal(response["Warnings"], &warnings); err != nil {
		t.Fatal(err)
	}

	if want := []string{"engine warning", "sbxr warning"}; !slices.Equal(warnings, want) {
		t.Fatalf("warnings = %#v, want %#v", warnings, want)
	}

	if got := string(response["Future"]); got != `{"ok":true}` {
		t.Fatalf("Future = %s, want preserved object", got)
	}
}

func decodeCreate(t *testing.T, body string) *createRequest {
	t.Helper()

	request, err := decodeCreateRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	return request
}

func decodeRawObject(t *testing.T, body []byte) rawObject {
	t.Helper()

	var object rawObject
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatal(err)
	}

	return object
}

func decodedPortBindings(t *testing.T, root rawObject) map[string][]rawObject {
	t.Helper()

	host := decodeRawObject(t, root["HostConfig"])

	var bindings map[string]jsontext.Value
	if err := json.Unmarshal(host["PortBindings"], &bindings); err != nil {
		t.Fatal(err)
	}

	decoded := make(map[string][]rawObject, len(bindings))
	for portKey, raw := range bindings {
		var values []rawObject
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}

		decoded[portKey] = values
	}

	return decoded
}

func assertBinding(
	t *testing.T,
	bindings map[string][]rawObject,
	portKey string,
	hostPort string,
) {
	t.Helper()

	values := bindings[portKey]
	if len(values) != 1 {
		t.Fatalf("%s bindings = %#v, want one", portKey, values)
	}

	gotIP, err := optionalString(values[0], "HostIp")
	if err != nil {
		t.Fatal(err)
	}

	gotPort, err := optionalString(values[0], "HostPort")
	if err != nil {
		t.Fatal(err)
	}

	if gotIP != "" || gotPort != hostPort {
		t.Fatalf("%s binding = %q:%q, want %q:%q", portKey, gotIP, gotPort, "", hostPort)
	}
}
