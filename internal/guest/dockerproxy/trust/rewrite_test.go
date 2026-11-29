package trust

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRewriteContainerCreateTrust(t *testing.T) {
	t.Parallel()

	document, err := decodeCreateDocument([]byte(`{
		"Image":"example:latest",
		"Env":["KEEP=request","SSL_CERT_FILE="],
		"FutureNumber":900719925474099312345,
		"HostConfig":{
			"PortBindings":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"}]},
			"FutureHostField":{"enabled":true}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}

	document.pinImage("sha256:immutable")

	record, err := document.injectTrust(
		"/var/lib/sbxr/trust/token",
		[]string{"KEEP=image", "NODE_EXTRA_CA_CERTS=", "IMAGE_ONLY=yes"},
		7,
	)
	if err != nil {
		t.Fatal(err)
	}

	body, err := document.marshal()
	if err != nil {
		t.Fatal(err)
	}

	root := decodeTestObject(t, body)
	if image := decodeTestString(t, root["Image"]); image != "sha256:immutable" {
		t.Fatalf("Image = %q, want immutable ID", image)
	}

	if got := string(root["FutureNumber"]); got != "900719925474099312345" {
		t.Fatalf("FutureNumber = %s, want exact unknown number", got)
	}

	host := decodeTestObject(t, root["HostConfig"])
	if got := string(host["PortBindings"]); got != `{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"}]}` {
		t.Fatalf("PortBindings = %s, want unchanged", got)
	}

	if got := string(host["FutureHostField"]); got != `{"enabled":true}` {
		t.Fatalf("FutureHostField = %s, want unchanged", got)
	}

	var binds []string
	if err := json.Unmarshal(host["Binds"], &binds); err != nil {
		t.Fatal(err)
	}

	if want := []string{"/var/lib/sbxr/trust/token:/run/sbxr:ro"}; !slices.Equal(binds, want) {
		t.Fatalf("Binds = %#v, want %#v", binds, want)
	}

	var environment []string
	if err := json.Unmarshal(root["Env"], &environment); err != nil {
		t.Fatal(err)
	}

	assertEnvironmentEntry(t, environment, "SSL_CERT_FILE=")
	assertEnvironmentEntry(t, environment, "NODE_EXTRA_CA_CERTS", false)
	assertEnvironmentEntry(t, environment, "REQUESTS_CA_BUNDLE=/run/sbxr/ca-bundle.pem")
	assertEnvironmentEntry(t, environment, "DENO_CERT=/run/sbxr/ca.pem")

	if record.Generation != 7 {
		t.Fatalf("report generation = %d, want 7", record.Generation)
	}

	if record.Skipped["SSL_CERT_FILE"] != skipReasonRequest {
		t.Fatalf("SSL_CERT_FILE skip = %q", record.Skipped["SSL_CERT_FILE"])
	}

	if record.Skipped["NODE_EXTRA_CA_CERTS"] != skipReasonImage {
		t.Fatalf("NODE_EXTRA_CA_CERTS skip = %q", record.Skipped["NODE_EXTRA_CA_CERTS"])
	}

	if slices.Contains(record.Injected, "SSL_CERT_FILE") ||
		slices.Contains(record.Injected, "NODE_EXTRA_CA_CERTS") {
		t.Fatalf("injected variables include skipped entries: %#v", record.Injected)
	}
}

func TestContainerCreateLabelPrecedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		labels       string
		defaultValue bool
		want         bool
		wantError    bool
	}{
		{name: "default on", labels: `{}`, defaultValue: true, want: true},
		{name: "default off", labels: `{}`, defaultValue: false, want: false},
		{name: "request turns on", labels: `{"dev.sbxr.ca-trust":"on"}`, defaultValue: false, want: true},
		{name: "request turns off", labels: `{"dev.sbxr.ca-trust":"off"}`, defaultValue: true, want: false},
		{name: "invalid request value", labels: `{"dev.sbxr.ca-trust":"yes"}`, defaultValue: true, wantError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			document, err := decodeCreateDocument([]byte(`{"Image":"example","Labels":` + test.labels + `}`))
			if err != nil {
				t.Fatal(err)
			}

			got, err := document.injectEnabled(test.defaultValue)
			if (err != nil) != test.wantError {
				t.Fatalf("injectEnabled error = %v, wantError %t", err, test.wantError)
			}

			if err == nil && got != test.want {
				t.Fatalf("injectEnabled = %t, want %t", got, test.want)
			}
		})
	}
}

func TestContainerCreateMountConflicts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{
			name: "bind exact",
			body: `{"Image":"example","HostConfig":{"Binds":["state:/run/sbxr"]}}`,
		},
		{
			name: "bind parent",
			body: `{"Image":"example","HostConfig":{"Binds":["state:/run:ro"]}}`,
		},
		{
			name: "bind child",
			body: `{"Image":"example","HostConfig":{"Binds":["state:/run/sbxr/custom:ro"]}}`,
		},
		{
			name: "structured mount",
			body: `{"Image":"example","HostConfig":{"Mounts":[{"Type":"volume","Target":"/run/sbxr"}]}}`,
		},
		{
			name: "tmpfs",
			body: `{"Image":"example","HostConfig":{"Tmpfs":{"/run/sbxr":"rw"}}}`,
		},
		{
			name: "anonymous volume",
			body: `{"Image":"example","Volumes":{"/run/sbxr":{}}}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			document, err := decodeCreateDocument([]byte(test.body))
			if err != nil {
				t.Fatal(err)
			}

			if _, err := document.injectTrust(filepath.Join(t.TempDir(), "bundle"), nil, 1); err == nil {
				t.Fatal("injectTrust succeeded, want mount conflict")
			}
		})
	}
}

func TestContainerCreatePreservesExistingEnvironmentEntries(t *testing.T) {
	t.Parallel()

	document, err := decodeCreateDocument([]byte(`{
		"Image":"example",
		"Env":["DUPLICATE=first","DUPLICATE=second","EMPTY=","NO_EQUALS"]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := document.injectTrust(filepath.Join(t.TempDir(), "bundle"), nil, 1); err != nil {
		t.Fatal(err)
	}

	body, err := document.marshal()
	if err != nil {
		t.Fatal(err)
	}

	root := decodeTestObject(t, body)

	var environment []string
	if err := json.Unmarshal(root["Env"], &environment); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"DUPLICATE=first", "DUPLICATE=second", "EMPTY=", "NO_EQUALS"} {
		assertEnvironmentEntry(t, environment, want)
	}
}

func decodeTestObject(t *testing.T, data []byte) rawObject {
	t.Helper()

	var object rawObject
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatal(err)
	}

	return object
}

func decodeTestString(t *testing.T, raw jsontext.Value) string {
	t.Helper()

	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}

	return value
}

func assertEnvironmentEntry(t *testing.T, environment []string, want string, exact ...bool) {
	t.Helper()

	for _, entry := range environment {
		if len(exact) == 0 && entry == want {
			return
		}

		if len(exact) > 0 && !exact[0] && strings.HasPrefix(entry, want+"=") {
			t.Fatalf("environment contains %q, want %s absent", entry, want)
		}
	}

	if len(exact) > 0 && !exact[0] {
		return
	}

	t.Fatalf("environment = %#v, want entry %q", environment, want)
}
