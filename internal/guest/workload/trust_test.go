package workload

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	unreadableBundle = "unreadable"
	absentBundle     = "absent"
	emptyTrust       = "empty"
	badFallback      = "bad-fallback"
	oldTrustEnv      = "SSL_CERT_FILE=/old"
	keepTrustEnv     = "KEEP=1"
	launchFailure    = "launch-failure"
	invalidTrust     = "invalid"
	nilTrust         = "nil"
)

func trustCertificate(t *testing.T, serial int64, ca bool) []byte {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  ca,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func putTrustFile(t *testing.T, name string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGuestTrustBundle(t *testing.T) {
	t.Parallel()

	ca, custom, fallback := trustCertificate(t, 1, true), trustCertificate(t, 2, true), trustCertificate(t, 3, true)
	for _, location := range []string{
		"etc/ssl/certs/ca-certificates.crt", "etc/ssl/cert.pem", "etc/pki/tls/certs/ca-bundle.crt",
		"etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", absentBundle, "absolute-symlink",
	} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")
			source := filepath.Join(root, location)
			want := custom

			switch location {
			case absentBundle:
				want = fallback
			case "absolute-symlink":
				source = filepath.Join(root, "custom.pem")
				putTrustFile(t, source, custom)

				link := filepath.Join(root, "etc", "ssl", "cert.pem")
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink("/custom.pem", link); err != nil {
					t.Fatal(err)
				}
			default:
				putTrustFile(t, source, custom)
			}

			if err := prepareTrust(root, run, ca, fallback); err != nil {
				t.Fatal(err)
			}

			for name, contents := range map[string][]byte{
				"ca.pem":        ca,
				"ca-bundle.pem": append(append(bytes.Clone(want), '\n'), ca...),
			} {
				data, err := os.ReadFile(filepath.Join(run, name))
				if err != nil || !bytes.Equal(data, contents) {
					t.Fatalf("%s contents differ: %v", name, err)
				}

				info, err := os.Stat(filepath.Join(run, name))
				if err != nil || info.Mode().Perm() != 0o444 {
					t.Fatalf("%s mode: %v %v", name, info, err)
				}
			}

			info, err := os.Stat(run)
			if err != nil || info.Mode().Perm() != 0o755 {
				t.Fatalf("runtime mode: %v %v", info, err)
			}

			if location != absentBundle {
				after, err := os.ReadFile(source)
				if err != nil || !bytes.Equal(after, custom) {
					t.Fatal("image bundle changed", err)
				}
			}
		})
	}
}

func TestGuestTrustBundleRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	ca := trustCertificate(t, 1, true)
	for _, kind := range []string{
		emptyTrust, "malformed", "oversized", "directory", unreadableBundle, "escaping-symlink",
		"invalid-ca", "empty-ca", "leaf-ca", "private-key", "trailing-block", "trailing-text", badFallback,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")
			source := filepath.Join(root, "etc", "ssl", "certs", "ca-certificates.crt")
			data, supplied, fallback := ca, ca, ca

			switch kind {
			case emptyTrust:
				data = nil
			case "malformed":
				data = []byte("not a certificate")
			case "oversized":
				data = bytes.Repeat([]byte("x"), (4<<20)+1)
			case "invalid-ca":
				supplied = []byte("bad CA")
			case "empty-ca":
				supplied = []byte{}
			case "leaf-ca":
				supplied = trustCertificate(t, 2, false)
			case "private-key":
				supplied = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret")})
			case "trailing-block":
				supplied = append(bytes.Clone(ca), ca...)
			case "trailing-text":
				supplied = append(bytes.Clone(ca), []byte("junk")...)
			case badFallback:
				fallback = nil
			}

			if kind != badFallback {
				putTrustFile(t, source, data)
			}

			switch kind {
			case "directory":
				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}

				if err := os.Mkdir(source, 0o755); err != nil {
					t.Fatal(err)
				}
			case unreadableBundle:
				if err := os.Chmod(source, 0); err != nil {
					t.Fatal(err)
				}
			case "escaping-symlink":
				outside := filepath.Join(t.TempDir(), "outside.pem")
				putTrustFile(t, outside, ca)

				if err := os.Remove(source); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink("../../../../"+outside, source); err != nil {
					t.Fatal(err)
				}
			}

			err := prepareTrust(root, run, supplied, fallback)
			if err == nil {
				t.Fatal("accepted invalid trust input")
			}

			if kind == unreadableBundle && !strings.Contains(err.Error(), "no read permission") {
				t.Fatalf("no-read-bit bundle did not fail explicit mode validation: %v", err)
			}

			if _, err := os.Stat(filepath.Join(run, "ca.pem")); !os.IsNotExist(err) {
				t.Fatal("invalid trust created CA", err)
			}
		})
	}
}

func TestTrustEnvForEveryExec(t *testing.T) {
	t.Parallel()

	env := []string{"PATH=/bin", oldTrustEnv, keepTrustEnv, "SSL_CERT_FILE=/duplicate", "NODE_EXTRA_CA_CERTS=/old"}
	before := append([]string{}, env...)
	got := trustEnv(env)

	want := []string{
		"PATH=/bin",
		keepTrustEnv,
		"SSL_CERT_FILE=/run/sbxr/ca-bundle.pem",
		"REQUESTS_CA_BUNDLE=/run/sbxr/ca-bundle.pem",
		"CURL_CA_BUNDLE=/run/sbxr/ca-bundle.pem",
		"GIT_SSL_CAINFO=/run/sbxr/ca-bundle.pem",
		"PIP_CERT=/run/sbxr/ca-bundle.pem",
		"AWS_CA_BUNDLE=/run/sbxr/ca-bundle.pem",
		"CARGO_HTTP_CAINFO=/run/sbxr/ca-bundle.pem",
		"DENO_CERT=/run/sbxr/ca-bundle.pem",
		"NODE_EXTRA_CA_CERTS=/run/sbxr/ca.pem",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("environment = %q, want %q", got, want)
	}

	if !reflect.DeepEqual(env, before) {
		t.Fatal("mutated source environment")
	}

	if !reflect.DeepEqual(trustEnv(got), want) {
		t.Fatal("duplicate trust variables")
	}

	for _, entry := range got {
		if strings.Contains(entry, "/old") {
			t.Fatal("retained old trust")
		}
	}
}

func TestGuestTrustBundleInitialization(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{emptyTrust, launchFailure, invalidTrust, nilTrust} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")
			supervisor := New(root, nil)
			supervisor.trustRun = run
			supervisor.rootsFile = filepath.Join(t.TempDir(), "mozilla.pem")
			ca := trustCertificate(t, 1, true)
			putTrustFile(t, supervisor.rootsFile, trustCertificate(t, 2, true))

			image := vm.ImageConfig{Env: []string{keepTrustEnv, oldTrustEnv}}
			if kind == launchFailure {
				image.Entrypoint = []string{"/missing"}
				image.User = "unknown"
			}

			if kind == invalidTrust {
				ca = []byte(invalidTrust)
			}

			if kind == nilTrust {
				ca = nil
			}

			status, err := supervisor.Start(t.Context(), "demo", image, ca)
			if kind == invalidTrust {
				if err == nil || status.State == stateRunning {
					t.Fatalf("trust failure accepted: %#v %v", status, err)
				}

				again, second := supervisor.Start(t.Context(), "demo", image, nil)
				if second == nil || !reflect.DeepEqual(status, again) {
					t.Fatalf("trust failure lost: %#v %v", again, second)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if status.State != stateRunning {
				t.Fatalf("status = %#v", status)
			}

			if kind == launchFailure && status.Workload != stateFailed {
				t.Fatal("ordinary launch failure lost")
			}

			if kind == nilTrust {
				if !reflect.DeepEqual(supervisor.image.Env, image.Env) {
					t.Fatal("nil CA changed environment")
				}

				if _, err := os.Stat(run); !os.IsNotExist(err) {
					t.Fatal("nil CA created trust", err)
				}

				return
			}

			if !reflect.DeepEqual(image.Env, []string{keepTrustEnv, oldTrustEnv}) {
				t.Fatal("mutated original image")
			}

			bundle, err := Bundle(root, "demo", supervisor.image, []string{"/usr/bin/env"})
			if err != nil && kind != launchFailure {
				t.Fatal(err)
			}

			if kind != launchFailure {
				assertTrustBundleEnv(t, bundle)
			}

			if _, err := supervisor.Start(
				t.Context(),
				"changed",
				vm.ImageConfig{},
				trustCertificate(t, 3, true),
			); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(run, "ca.pem"))
			if err != nil || !bytes.Equal(data, ca) {
				t.Fatal("duplicate initialize replaced root", err)
			}
		})
	}
}

func assertTrustBundleEnv(t *testing.T, data []byte) {
	t.Helper()

	var config struct {
		Process struct {
			Env []string `json:"env"`
		} `json:"process"`
		Mounts []mount `json:"mounts"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(config.Process.Env, "SSL_CERT_FILE=/run/sbxr/ca-bundle.pem") ||
		!slices.Contains(config.Process.Env, "NODE_EXTRA_CA_CERTS=/run/sbxr/ca.pem") {
		t.Fatalf("missing trust env: %q", config.Process.Env)
	}

	runSeen := false

	for _, m := range config.Mounts {
		if m.Destination == "/run" {
			runSeen = true
		}

		if m.Destination == "/run/sbxr" {
			if !runSeen || !slices.Contains(m.Options, "ro") {
				t.Fatal("trust mount order or permissions")
			}

			return
		}
	}

	t.Fatal("missing trust bind mount")
}

func TestGuestTrustBundleRejectsHiddenMalformedPEM(t *testing.T) {
	t.Parallel()
	ca := trustCertificate(t, 1, true)
	malformed := append([]byte("-----BEGIN CERTIFICATE-----\nbroken\n-----END CERTIFICATE-----\n"), ca...)

	for _, kind := range []string{"ca", "image"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")

			supplied := ca
			if kind == "ca" {
				supplied = malformed
			} else {
				putTrustFile(t, filepath.Join(root, "etc", "ssl", "cert.pem"), malformed)
			}

			if err := prepareTrust(root, run, supplied, ca); err == nil {
				t.Fatal("skipped malformed certificate before valid certificate")
			}
		})
	}
}

func TestTrustEnvForEveryExecProcess(t *testing.T) {
	t.Parallel()

	for _, state := range []string{stateRunning, "exited", stateFailed, "none"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			supervisor := New(t.TempDir(), nil)
			supervisor.trustRun = filepath.Join(t.TempDir(), "sbxr")
			supervisor.rootsFile = filepath.Join(t.TempDir(), "mozilla.pem")
			putTrustFile(t, supervisor.rootsFile, trustCertificate(t, 2, true))

			if _, err := supervisor.Start(
				t.Context(),
				"demo",
				vm.ImageConfig{Env: []string{oldTrustEnv}},
				trustCertificate(t, 1, true),
			); err != nil {
				t.Fatal(err)
			}

			supervisor.status.Workload = state
			dir := t.TempDir()

			args, cleanup, err := supervisor.execArgs(dir, proto.ExecRequest{Argv: []string{"/usr/bin/env"}})
			defer cleanup()

			if err != nil {
				t.Fatal(err)
			}

			process, err := os.ReadFile(filepath.Join(dir, "process.json"))
			if err != nil {
				t.Fatal(err)
			}

			var decoded struct {
				Env []string `json:"env"`
			}
			if err := json.Unmarshal(process, &decoded); err != nil {
				t.Fatal(err)
			}

			if !slices.Contains(decoded.Env, "SSL_CERT_FILE=/run/sbxr/ca-bundle.pem") ||
				slices.Contains(decoded.Env, oldTrustEnv) {
				t.Fatalf("exec environment = %q", decoded.Env)
			}

			if state == stateRunning {
				if args[0] != "exec" {
					t.Fatalf("live command = %q", args)
				}

				return
			}

			if args[0] != "run" {
				t.Fatalf("fresh command = %q", args)
			}

			bundle, err := os.ReadFile(filepath.Join(dir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}

			assertTrustBundleEnv(t, bundle)
		})
	}
}

func TestGuestTrustBundlePriorityAndMozillaFallback(t *testing.T) {
	t.Parallel()
	ca := trustCertificate(t, 1, true)

	mozilla, err := os.ReadFile("../../host/roots/mozilla.pem")
	if err != nil {
		t.Fatal(err)
	}

	root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")
	if err := prepareTrust(root, run, ca, mozilla); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(run, "ca-bundle.pem"))
	if err != nil || !bytes.Equal(data, append(append(bytes.Clone(mozilla), '\n'), ca...)) {
		t.Fatal("Mozilla fallback changed", err)
	}

	first := trustCertificate(t, 2, true)
	putTrustFile(t, filepath.Join(root, "etc", "ssl", "certs", "ca-certificates.crt"), first)
	putTrustFile(t, filepath.Join(root, "etc", "ssl", "cert.pem"), []byte("lower priority malformed bundle"))

	run = filepath.Join(t.TempDir(), "sbxr")
	if err := prepareTrust(root, run, ca, nil); err != nil {
		t.Fatal(err)
	}

	data, err = os.ReadFile(filepath.Join(run, "ca-bundle.pem"))
	if err != nil || !bytes.Equal(data, append(append(bytes.Clone(first), '\n'), ca...)) {
		t.Fatal("bundle priority changed", err)
	}
}

func TestGuestTrustRejectsInlinePEMDelimiter(t *testing.T) {
	t.Parallel()

	ca := trustCertificate(t, 1, true)
	for _, prefix := range []string{"text", " ", "\t", "comment\ntext"} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			root, run := t.TempDir(), filepath.Join(t.TempDir(), "sbxr")
			putTrustFile(t, filepath.Join(root, "etc", "ssl", "cert.pem"), append([]byte(prefix), ca...))

			if err := prepareTrust(root, run, ca, ca); err == nil {
				t.Fatal("accepted PEM delimiter inside a line")
			}
		})
	}
}

func TestGuestTrustImageDoesNotRequireFallback(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ca, custom := trustCertificate(t, 1, true), trustCertificate(t, 2, true)
	putTrustFile(t, filepath.Join(root, "etc", "ssl", "cert.pem"), custom)
	supervisor := New(root, nil)
	supervisor.trustRun = filepath.Join(t.TempDir(), "sbxr")
	supervisor.rootsFile = filepath.Join(t.TempDir(), "missing.pem")

	status, err := supervisor.Start(t.Context(), "demo", vm.ImageConfig{}, ca)
	if err != nil || status.Workload != "none" {
		t.Fatalf("image trust required fallback: %#v %v", status, err)
	}

	data, err := os.ReadFile(filepath.Join(supervisor.trustRun, "ca-bundle.pem"))
	if err != nil || !bytes.Equal(data, append(append(bytes.Clone(custom), '\n'), ca...)) {
		t.Fatal("image trust not installed", err)
	}
}
