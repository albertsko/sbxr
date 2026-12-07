package network

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const (
	dohTestName       = "example.test."
	dohTrailingReply  = "trailing"
	dohCaseReply      = "case insensitive"
	dohNegativeReply  = "NXDOMAIN"
	dohTruncatedReply = "TC bit"
	dohTestHostname   = "security.cloudflare-dns.com"
)

func dohFixture(t *testing.T, handler http.HandlerFunc) (*http.Client, *httptest.Server) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{dohTestHostname},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(cert)

	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS12,
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	client := newDoHClientWithDialer(func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	})
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots

	t.Cleanup(client.CloseIdleConnections)

	return client, server
}

func TestDoHExchange(t *testing.T) {
	t.Parallel()
	t.Run("replies", testDoHReplies)
	t.Run("transport", testDoHTransport)
	t.Run("request", func(t *testing.T) {
		t.Parallel()

		q := new(dns.Msg).SetQuestion(dohTestName, dns.TypeA)
		client, _ := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.Host != dohTestHostname || r.URL.Path != "/dns-query" {
				t.Errorf("request = %s %s%s", r.Method, r.Host, r.URL.Path)
			}

			if r.TLS.ServerName != dohTestHostname {
				t.Errorf("SNI = %q", r.TLS.ServerName)
			}

			for _, header := range []string{"Accept", "Content-Type"} {
				if r.Header.Get(header) != "application/dns-message" {
					t.Errorf("%s = %q", header, r.Header.Get(header))
				}
			}

			wire, _ := io.ReadAll(r.Body)

			request := new(dns.Msg)
			if err := request.Unpack(wire); err != nil {
				t.Error(err)
				return
			}

			if request.Id != q.Id || len(request.Question) != 1 || request.Question[0] != q.Question[0] {
				t.Errorf("request = %v", request)
			}

			answer := new(dns.Msg).SetReply(request)
			answer.Compress = true
			answer.Answer = []dns.RR{
				&dns.A{
					Hdr: dns.RR_Header{Name: dohTestName, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.IPv4(192, 0, 2, 1),
				},
			}
			answer.Ns = []dns.RR{
				&dns.NS{
					Hdr: dns.RR_Header{Name: dohTestName, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 60},
					Ns:  "ns.example.test.",
				},
			}
			answer.Extra = []dns.RR{
				&dns.A{
					Hdr: dns.RR_Header{Name: "ns.example.test.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.IPv4(192, 0, 2, 2),
				},
			}

			reply, err := answer.Pack()
			if err != nil {
				t.Error(err)
				return
			}

			w.Header().Set("Content-Type", "application/dns-message")
			w.Write(reply)
		})

		result, err := exchangeDoH(t.Context(), client, q)
		if err != nil {
			t.Fatal(err)
		}

		if len(result.Question) != 1 || result.Question[0] != q.Question[0] {
			t.Fatalf("question = %v", result.Question)
		}
	})
}

func testDoHReplies(t *testing.T) {
	t.Helper()
	t.Parallel()

	for _, name := range []string{
		"status", "mime", "oversized", "malformed", dohTrailingReply, "id", "qr", "wrong opcode", "name",
		"type", "class", "count", "extra question",
		dohCaseReply, dohNegativeReply, dohTruncatedReply,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			q := new(dns.Msg).SetQuestion(dohTestName, dns.TypeA)
			client, _ := dohFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				reply := new(dns.Msg).SetReply(q)

				switch name {
				case "id":
					reply.Id++
				case "qr":
					reply.Response = false
				case "wrong opcode":
					reply.Opcode = dns.OpcodeStatus
				case "name":
					reply.Question[0].Name = "other.test."
				case "type":
					reply.Question[0].Qtype = dns.TypeAAAA
				case "class":
					reply.Question[0].Qclass = dns.ClassCHAOS
				case "extra question":
					reply.Question = append(
						reply.Question,
						dns.Question{Name: "other.test.", Qtype: dns.TypeA, Qclass: dns.ClassINET},
					)
				case "count":
					reply.Question = nil
				case dohCaseReply:
					reply.Question[0].Name = "EXAMPLE.TEST."
				case dohNegativeReply:
					reply.Rcode = dns.RcodeNameError
				case dohTruncatedReply:
					reply.Truncated = true
				}

				if name == dohTrailingReply {
					reply.Answer = []dns.RR{
						&dns.A{
							Hdr: dns.RR_Header{Name: dohTestName, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
							A:   net.IPv4(192, 0, 2, 1),
						},
					}
				}

				body, _ := reply.Pack()

				w.Header().Set("Content-Type", "application/dns-message")

				switch name {
				case "status":
					w.WriteHeader(http.StatusBadGateway)
				case "mime":
					w.Header().Set("Content-Type", "text/plain")
				case "oversized":
					body = append(body, make([]byte, 65536-len(body))...)
				case dohTrailingReply:
					body = append(body, 0xff)
				case "malformed":
					body = []byte{0}
				}

				w.Write(body)
			})
			_, err := exchangeDoH(t.Context(), client, q)

			valid := name == dohCaseReply || name == dohNegativeReply || name == dohTruncatedReply
			if (err == nil) != valid {
				t.Fatalf("exchange error = %v, valid = %v", err, valid)
			}
		})
	}
}

func testDoHTransport(t *testing.T) {
	t.Helper()
	t.Parallel()
	t.Run("bootstrap", func(t *testing.T) {
		t.Parallel()

		endpoints := []string{"1.1.1.2:443", "1.0.0.2:443", "[2606:4700:4700::1112]:443", "[2606:4700:4700::1002]:443"}
		for i, endpoint := range endpoints {
			t.Run(endpoint, func(t *testing.T) {
				t.Parallel()
				client, server := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
					wire, _ := io.ReadAll(r.Body)

					q := new(dns.Msg)
					if err := q.Unpack(wire); err != nil {
						t.Error(err)
						return
					}

					reply, _ := new(dns.Msg).SetReply(q).Pack()

					w.Header().Set("Content-Type", "application/dns-message")
					w.Write(reply)
				})
				roots := client.Transport.(*http.Transport).TLSClientConfig.RootCAs

				var listenConfig net.ListenConfig

				closed, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}

				unavailable := closed.Addr().String()
				if err := closed.Close(); err != nil {
					t.Fatal(err)
				}

				attempts := 0
				client = newDoHClientWithDialer(func(ctx context.Context, network, address string) (net.Conn, error) {
					if attempts >= len(endpoints) || address != endpoints[attempts] {
						t.Errorf("bootstrap attempt %d = %s", attempts, address)
					}

					attempts++

					target := server.Listener.Addr().String()
					if address != endpoint {
						target = unavailable
					}

					var dialer net.Dialer

					return dialer.DialContext(ctx, network, target)
				})
				client.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
				t.Cleanup(client.CloseIdleConnections)

				q := new(dns.Msg).SetQuestion(dohTestName, dns.TypeA)
				for range 2 {
					if _, err := exchangeDoH(t.Context(), client, q); err != nil {
						t.Fatal(err)
					}
				}

				if attempts != i+1 {
					t.Fatalf("dial attempts = %d, want %d (connection reused)", attempts, i+1)
				}
			})
		}
	})
	t.Run("redirect", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32

		destination := httptest.NewServer(
			http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusBadGateway) },
			),
		)
		defer destination.Close()

		client, _ := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
		})
		// Allow the destination socket so following a redirect is observable.
		transport := client.Transport.(*http.Transport)
		originalDial := transport.DialContext
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == strings.TrimPrefix(destination.URL, "http://") {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, address)
			}

			return originalDial(ctx, network, address)
		}

		_, err := exchangeDoH(t.Context(), client, new(dns.Msg).SetQuestion(dohTestName, dns.TypeA))
		if err == nil || hits.Load() != 0 {
			t.Fatalf("redirect error = %v, destination requests = %d", err, hits.Load())
		}
	})
	t.Run("untrusted", func(t *testing.T) {
		t.Parallel()

		var hits atomic.Int32

		client, _ := dohFixture(t, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
		client.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()

		_, err := exchangeDoH(t.Context(), client, new(dns.Msg).SetQuestion(dohTestName, dns.TypeA))
		if err == nil || hits.Load() != 0 {
			t.Fatalf("TLS error = %v, requests = %d", err, hits.Load())
		}
	})
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		client, _ := dohFixture(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/dns-message")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})

		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()

		started := time.Now()

		_, err := exchangeDoH(ctx, client, new(dns.Msg).SetQuestion(dohTestName, dns.TypeA))
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 6*time.Second {
			t.Fatalf("timeout after %s: %v", time.Since(started), err)
		}
	})
	t.Run("proxy", func(t *testing.T) {
		t.Parallel()

		client := newDoHClient()
		if client.Transport.(*http.Transport).Proxy != nil {
			t.Fatal("environment proxies are enabled")
		}
	})
}

func TestDoHNilQuery(t *testing.T) {
	t.Parallel()

	answer, err := exchangeDoH(t.Context(), newDoHClient(), nil)
	if err == nil || answer != nil {
		t.Fatalf("nil query returned answer %v, error %v", answer, err)
	}
}
