package dockerproxy

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func FuzzRewriteContainerCreate(f *testing.F) {
	f.Add(
		"/v1.51/containers/create",
		`{"Image":"example:test","HostConfig":{"PortBindings":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":""}]}}}`,
		"443/tcp",
	)
	f.Add(
		"/containers/create",
		`{"Image":"example:test","ExposedPorts":{"80/tcp":{}},"HostConfig":{"PublishAllPorts":true}}`,
		"53/udp",
	)
	f.Add("/v1.x/containers/create", `{}`, "80/tcp")
	f.Add("/v1.51/containers/create", `{`, "invalid")
	f.Add(
		"/v1.51/containers/create",
		`{
			"Image":"sha256:immutable",
			"Env":["SSL_CERT_FILE=","NODE_EXTRA_CA_CERTS=/custom.pem"],
			"Labels":{"dev.sbxr.ca-trust":"on"},
			"Future":{"number":900719925474099312345},
			"HostConfig":{
				"Binds":["/var/lib/sbxr/bundle:/run/sbxr:ro"],
				"PortBindings":{"443/tcp":[{"HostIp":"::","HostPort":""}]}
			}
		}`,
		"8443/tcp",
	)

	f.Fuzz(func(t *testing.T, path string, body string, imagePort string) {
		request := new(http.Request)
		request.Method = http.MethodPost
		request.URL = &url.URL{Path: path} //nolint:exhaustruct // Only Path participates in route matching.

		if _, ok := createRoute(request); !ok {
			return
		}

		create, err := decodeCreateRequest([]byte(body))
		if err != nil {
			return
		}

		if err := create.expandPublishedPorts([]string{imagePort}); err != nil {
			return
		}

		requests := create.portRequests()

		admitted := make([]guestapi.AdmittedPort, 0, len(requests))
		for index, port := range requests {
			admitted = append(admitted, guestapi.AdmittedPort{
				Protocol:      port.Protocol,
				ContainerPort: port.ContainerPort,
				HostPort:      uint16(20000 + index), // #nosec G115 -- Port bindings are capped at 4096.
			})
		}

		rewritten, err := create.marshal(admitted)
		if err != nil {
			t.Fatal(err)
		}

		roundTrip, err := decodeCreateRequest(rewritten)
		if err != nil {
			t.Fatalf("decode rewritten request: %v", err)
		}

		if got := len(roundTrip.portRequests()); got != len(requests) {
			t.Fatalf("rewritten port count = %d, want %d", got, len(requests))
		}
	})
}
