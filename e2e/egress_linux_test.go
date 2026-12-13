//go:build egress

package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const (
	originIP = "192.0.2.10"
	apiHost  = "api.sbxr.test"
	altHost  = "other.sbxr.test"
	badHost  = "wrong.sbxr.test"
)

// Run via scripts/ci/egress.sh. The owner reads the system resolver and trust
// store, so both files and the privileged ports need private namespaces.
func TestGuestCredentialIsolation(t *testing.T) {
	t.Parallel()

	dir, binary := os.Getenv("SBXR_EGRESS_DIR"), os.Getenv("SBXR_E2E_BINARY")
	if dir == "" || binary == "" {
		t.Fatal("run scripts/ci/egress.sh on a disposable Ubuntu KVM runner")
	}

	serveDNS(t)
	serveOrigin(t, dir)

	root := t.TempDir()
	cli := lifecycleCLI{binary: binary, env: sandbox(t, root), root: root}

	image := egressImage(t, dir)
	for _, name := range []string{"approved", "peer"} {
		cli.add(t, name, image)
		cli.run(t, 0, configCommand, name, "--dns", "host", "--egress", "allowlist",
			"--allow-domain", apiHost, "--allow-domain", altHost, "--allow-domain", badHost)
	}

	for _, host := range []string{apiHost, badHost} {
		cli.run(t, 0, "cred", "add", "approved", "--host", host, "--env", "SBXR_TEST_TOKEN")
	}

	cli.run(t, 0, startCommand, "peer")
	caller := cli
	caller.env = append(caller.env, "SBXR_TEST_TOKEN=disposable-fixture-value")
	caller.run(t, 0, startCommand, "approved")

	check := func(vm, mode, target, want string) {
		t.Helper()

		got := cli.run(t, 0, execCommand, vm, "--", probePath, mode, target)
		if got != want {
			t.Fatalf("%s %s %s: got %q, want %q", vm, mode, target, got, want)
		}
	}

	check("approved", "deny-name", "blocked.sbxr.test", "")
	check("approved", "deny-ip", originIP+":443", "")
	check("approved", "get", apiHost+"/approved", "200\nok")
	// The same IP is still unreachable from a VM with no DNS grant.
	check("peer", "deny-ip", originIP+":443", "")
	check("peer", "get", apiHost+"/peer", "200\nok")
	check("approved", "get", altHost+"/other", "200\nok")
	// The origin's certificate omits this approved hostname.
	check("approved", "get", badHost+"/wrong", "502\n")
}

func serveDNS(t *testing.T) {
	t.Helper()

	var lc net.ListenConfig

	conn, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:53")
	if err != nil {
		t.Fatal(err)
	}

	var server dns.Server

	server.PacketConn = conn
	server.Handler = dns.HandlerFunc(func(w dns.ResponseWriter, query *dns.Msg) {
		q := query.Question[0]
		if q.Name == "blocked.sbxr.test." {
			t.Error("resolver received a denied query")
		}

		reply := new(dns.Msg).SetReply(query)

		reply.RecursionAvailable = true
		if q.Qtype == dns.TypeA {
			reply.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
				A:   net.ParseIP(originIP),
			}}
		}

		if err := w.WriteMsg(reply); err != nil {
			t.Error(err)
		}
	})

	t.Cleanup(func() {
		if err := server.Shutdown(); err != nil {
			t.Error(err)
		}
	})

	go func() {
		if err := server.ActivateAndServe(); err != nil {
			t.Error(err)
		}
	}()
}

func serveOrigin(t *testing.T, dir string) {
	t.Helper()

	var lc net.ListenConfig

	listener, err := lc.Listen(t.Context(), "tcp4", originIP+":443")
	if err != nil {
		t.Fatal(err)
	}

	var server http.Server

	server.ReadHeaderTimeout = 10 * time.Second
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Values("Authorization")
		switch r.Host + r.URL.Path {
		case apiHost + "/approved":
			if len(auth) != 1 || auth[0] != "Bearer disposable-fixture-value" {
				t.Error("origin did not receive exactly one expected credential")
			}
		case apiHost + "/peer", altHost + "/other":
			if len(auth) != 0 {
				t.Error("credential leaked across VM or hostname")
			}
		default:
			t.Errorf("unexpected upstream request: %s %s", r.Host, r.URL.Path)
		}

		_, _ = io.WriteString(w, "ok")
	})

	t.Cleanup(func() { _ = server.Close() })

	go func() {
		if err := server.ServeTLS(listener, dir+"/server.pem", dir+"/key.pem"); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve HTTPS: %v", err)
		}
	}()
}

func egressImage(t *testing.T, dir string) string {
	t.Helper()

	var layer, archive bytes.Buffer

	files := tar.NewWriter(&layer)

	for path, name := range map[string]string{
		"probe":                             "probe",
		"etc/ssl/certs/ca-certificates.crt": "server.pem",
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		write(t, files, path, data)
	}

	if err := files.Close(); err != nil {
		t.Fatal(err)
	}

	config := fmt.Appendf(nil, `{"os":"linux","architecture":%q,"rootfs":{"type":"layers","diff_ids":["sha256:%x"]}}`,
		runtime.GOARCH, sha256.Sum256(layer.Bytes()))
	name := fmt.Sprintf("%x.json", sha256.Sum256(config))
	layout := tar.NewWriter(&archive)
	write(t, layout, name, config)
	write(t, layout, "layer.tar", layer.Bytes())
	write(t, layout, "manifest.json", fmt.Appendf(nil, `[{"Config":%q,"Layers":["layer.tar"]}]`, name))

	if err := layout.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "egress.tar")
	if err := os.WriteFile(path, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}
