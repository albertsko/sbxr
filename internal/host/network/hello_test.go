package network

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

const helloTestHost = "api.example"

func helloVector(data []byte) []byte {
	return append([]byte{byte(len(data) >> 8), byte(len(data))}, data...)
}

func helloExtension(kind uint16, data []byte) []byte {
	return append([]byte{byte(kind >> 8), byte(kind)}, helloVector(data)...)
}

func helloSNI(host string) []byte {
	return helloExtension(0, helloVector(append([]byte{0}, helloVector([]byte(host))...)))
}

func helloHandshake(extensions []byte) []byte {
	body := append([]byte{3, 3}, make([]byte, 32)...)
	body = append(body, 0, 0, 2, 0x13, 1, 1, 0)
	body = append(body, helloVector(extensions)...)

	return append([]byte{1, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}
func helloRecord(body []byte) []byte { return append([]byte{22, 3, 1}, helloVector(body)...) }

func TestClientHelloReplay(t *testing.T) {
	t.Parallel()

	sni := helloSNI(helloTestHost)
	valid := helloHandshake(sni)
	duplicateNames := helloExtension(
		0,
		helloVector(
			append(
				append([]byte{0}, helloVector([]byte(helloTestHost))...),
				append([]byte{0}, helloVector([]byte("other.example"))...)...),
		),
	)

	cases := []struct {
		name string
		wire []byte
		want clientHello
	}{
		{"valid", helloRecord(valid), clientHello{host: helloTestHost, valid: true}},
		{
			"following bytes",
			append(helloRecord(append(bytes.Clone(valid), 2, 0, 0, 0)), 23, 3, 3, 0, 1, 42),
			clientHello{host: helloTestHost, valid: true},
		},
		{
			"records",
			append(helloRecord(valid[:2]), helloRecord(valid[2:])...),
			clientHello{host: helloTestHost, valid: true},
		},
		{"no SNI", helloRecord(helloHandshake(nil)), clientHello{}},
		{"duplicate SNI", helloRecord(helloHandshake(append(bytes.Clone(sni), sni...))), clientHello{}},
		{"duplicate names", helloRecord(helloHandshake(duplicateNames)), clientHello{}},
		{"malformed extension", helloRecord(helloHandshake([]byte{0, 0, 0, 99})), clientHello{}},
		{
			"ECH",
			helloRecord(helloHandshake(append(bytes.Clone(sni), helloExtension(0xfe0d, []byte{0})...))),
			clientHello{host: helloTestHost, ech: true},
		},
		{
			"unknown extension",
			helloRecord(helloHandshake(append(bytes.Clone(sni), helloExtension(12345, []byte{1, 2})...))),
			clientHello{host: helloTestHost, valid: true},
		},
		{
			"malformed ALPN",
			helloRecord(helloHandshake(append(bytes.Clone(sni), helloExtension(16, []byte{0, 3, 2, 'h'})...))),
			clientHello{},
		},
		{
			"empty ALPN name",
			helloRecord(helloHandshake(append(bytes.Clone(sni), helloExtension(16, []byte{0, 1, 0})...))),
			clientHello{},
		},
		{
			"valid ALPN",
			helloRecord(helloHandshake(append(bytes.Clone(sni), helloExtension(16, []byte{0, 3, 2, 'h', '2'})...))),
			clientHello{host: helloTestHost, valid: true},
		},

		{"non TLS", []byte("GET / HTTP/1.1\r\n\r\n"), clientHello{}},
		{"EOF", nil, clientHello{}},
		{"partial header", []byte{22, 3}, clientHello{}},
		{"partial body", helloRecord(valid)[:20], clientHello{}},
		{"oversized handshake", helloRecord([]byte{1, 1, 0, 0}), clientHello{}},
		{"invalid host", helloRecord(helloHandshake(helloSNI("api.example:443"))), clientHello{}},
		{
			"duplicate unknown extension",
			helloRecord(
				helloHandshake(
					append(bytes.Clone(sni), append(helloExtension(12345, nil), helloExtension(12345, nil)...)...),
				),
			),
			clientHello{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, chunk := range []int{1, 7, 65536} {
				conn, peer := helloTCPPair(t)
				conn.SetDeadline(time.Now().Add(10 * time.Second))
				peer.SetDeadline(time.Now().Add(10 * time.Second))

				done := make(chan error, 1)

				go func() {
					defer peer.CloseWrite()

					for start := 0; start < len(tc.wire); start += chunk {
						if _, err := peer.Write(tc.wire[start:min(start+chunk, len(tc.wire))]); err != nil {
							done <- err
							return
						}
					}

					done <- nil
				}()

				replay, got, err := peekClientHello(conn)
				if err != nil {
					t.Fatal(err)
				}

				if got != tc.want {
					t.Errorf("hello = %+v, want %+v", got, tc.want)
				}

				if replay.LocalAddr() != conn.LocalAddr() || replay.RemoteAddr() != conn.RemoteAddr() {
					t.Fatal("addresses changed")
				}

				replay.SetReadDeadline(time.Now().Add(10 * time.Second))

				raw, err := io.ReadAll(replay)
				if err != nil || !bytes.Equal(raw, tc.wire) {
					t.Fatalf("replay got %x, want %x: %v", raw, tc.wire, err)
				}

				if _, err := replay.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
					t.Fatalf("lost EOF: %v", err)
				}

				replay.Close()

				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestClientHelloReplayDeadline(t *testing.T) {
	t.Parallel()

	for name, prefix := range map[string][]byte{"silent": nil, "partial record": {22, 3, 1, 0, 20, 1, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, peer := net.Pipe()
			defer conn.Close()
			defer peer.Close()

			conn.SetDeadline(time.Now().Add(8 * time.Second))

			prefixDone := make(chan error, 1)

			go func() {
				if len(prefix) == 0 {
					prefixDone <- nil
					return
				}

				_, err := peer.Write(prefix)
				prefixDone <- err
			}()

			start := time.Now()

			replay, hello, err := peekClientHello(conn)
			if err != nil || hello.valid {
				t.Fatalf("stalled inspection: %+v %v", hello, err)
			}

			if elapsed := time.Since(start); elapsed < 4*time.Second || elapsed > 7*time.Second {
				t.Fatalf("inspection took %v", elapsed)
			}

			if err := <-prefixDone; err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)

			go func() { _, writeErr := peer.Write([]byte("after deadline")); done <- writeErr }()

			want := append(bytes.Clone(prefix), []byte("after deadline")...)

			data := make([]byte, len(want))
			if _, err := io.ReadFull(replay, data); err != nil || !bytes.Equal(data, want) {
				t.Fatalf("inspection deadline not cleared: %q %v", data, err)
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}

			replay.Close()

			if _, err := peer.Write([]byte{1}); !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("close not delegated: %v", err)
			}
		})
	}
}

func TestClientHelloReplayTLS(t *testing.T) {
	t.Parallel()

	now := time.Now()

	a, err := newAuthority(now)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := a.certificate(helloTestHost, now)
	if err != nil {
		t.Fatal(err)
	}

	roots := authorityRoot(t, a)
	pool := x509.NewCertPool()
	pool.AddCert(roots)

	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()

	conn.SetDeadline(time.Now().Add(10 * time.Second))
	peer.SetDeadline(time.Now().Add(10 * time.Second))

	done := make(chan error, 1)

	go func() {
		client := tls.Client(peer, &tls.Config{ServerName: helloTestHost, RootCAs: pool, MinVersion: tls.VersionTLS12})
		done <- client.HandshakeContext(t.Context())
	}()

	replay, hello, err := peekClientHello(conn)
	if err != nil || !hello.valid || hello.host != helloTestHost {
		t.Fatalf("real TLS hello: %+v %v", hello, err)
	}

	server := tls.Server(replay, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
	if err := server.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func helloTCPPair(t *testing.T) (*net.TCPConn, *net.TCPConn) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	peer, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { peer.Close() })

	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { conn.Close() })

	return conn.(*net.TCPConn), peer.(*net.TCPConn)
}

func TestClientHelloReplayMalformedVectors(t *testing.T) {
	t.Parallel()

	good := helloHandshake(helloSNI(helloTestHost))[4:]

	for _, tc := range []struct {
		name   string
		offset int
		value  byte
	}{
		{"session length", 34, 255},
		{"cipher length", 36, 3},
		{"empty ciphers", 36, 0},
		{"compression length", 39, 0},
		{"missing null compression", 40, 1},
		{"extension length", 42, 255},
		{"SNI extension length", 46, 255},
		{"SNI list length", 48, 255},
		{"SNI name type", 49, 1},
		{"SNI name length", 51, 255},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := bytes.Clone(good)

			body[tc.offset] = tc.value
			if got := parseClientHello(body); got.valid {
				t.Fatalf("malformed hello eligible: %+v", got)
			}
		})
	}

	for size := range len(good) {
		if got := parseClientHello(good[:size]); got.valid {
			t.Fatalf("truncated at %d: %+v", size, got)
		}
	}
}

func TestClientHelloReplayCaptureLimit(t *testing.T) {
	t.Parallel()
	// The handshake fits 64 KiB, but its record framing does not.
	handshake := append([]byte{1, 0, 255, 252}, make([]byte, 65532)...)

	var wire []byte
	for start := 0; start < len(handshake); start += 16384 {
		wire = append(wire, helloRecord(handshake[start:min(start+16384, len(handshake))])...)
	}

	source := bytes.NewReader(wire)

	captured, hello, err := captureClientHello(source)
	if err != nil || hello.valid || len(captured) > 65536 {
		t.Fatalf("capture limit: %d %+v %v", len(captured), hello, err)
	}

	replay, err := io.ReadAll(io.MultiReader(bytes.NewReader(captured), source))
	if err != nil || !bytes.Equal(replay, wire) {
		t.Fatal("size limit lost bytes")
	}
}

func TestClientHelloReplayConcurrentReads(t *testing.T) {
	t.Parallel()
	conn, peer := helloTCPPair(t)
	wire := helloRecord(helloHandshake(append(helloSNI(helloTestHost), helloExtension(12345, make([]byte, 15000))...)))
	wire = append(wire, bytes.Repeat([]byte{42}, 4096)...)
	done := make(chan error, 1)

	go func() {
		defer peer.CloseWrite()

		_, err := peer.Write(wire)
		done <- err
	}()

	replay, hello, err := peekClientHello(conn)
	if err != nil || !hello.valid {
		t.Fatalf("peek: %+v %v", hello, err)
	}

	replay.SetReadDeadline(time.Now().Add(10 * time.Second))

	start := make(chan struct{})
	results := make(chan []byte, 16)

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			<-start

			var (
				received []byte
				one      [1]byte
			)
			for {
				n, readErr := replay.Read(one[:])
				received = append(received, one[:n]...)

				if readErr != nil {
					if !errors.Is(readErr, io.EOF) {
						t.Errorf("read: %v", readErr)
					}

					break
				}
			}

			results <- received
		})
	}

	close(start)
	wg.Wait()
	close(results)

	var (
		got  [256]int
		want [256]int
	)
	for _, b := range wire {
		want[b]++
	}

	for result := range results {
		for _, b := range result {
			got[b]++
		}
	}

	if got != want {
		t.Fatal("concurrent reads lost or duplicated bytes")
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestClientHelloReplayRecognizedExtensions(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		kind uint16
		good []byte
		bad  []byte
	}{
		{"ALPN", 16, []byte{0, 3, 2, 'h', '2'}, []byte{0, 2, 2, 'h'}},
		{"status request", 5, []byte{1, 0, 0, 0, 0}, []byte{1, 0, 1, 0, 0}},
		{"supported groups", 10, []byte{0, 2, 0, 29}, []byte{0, 1, 0}},
		{"point formats", 11, []byte{1, 0}, []byte{0}},
		{"signature algorithms", 13, []byte{0, 2, 4, 3}, []byte{0, 1, 4}},
		{"certificate signature algorithms", 50, []byte{0, 2, 4, 3}, []byte{0, 1, 4}},
		{"renegotiation info", 0xff01, []byte{0}, []byte{1}},
		{"extended master secret", 23, nil, []byte{0}},
		{"SCT", 18, nil, []byte{0}},
		{"supported versions", 43, []byte{2, 3, 4}, []byte{1, 3}},
		{"cookie", 44, []byte{0, 1, 1}, []byte{0, 0}},
		{"key share", 51, []byte{0, 5, 0, 29, 0, 1, 1}, []byte{0, 4, 0, 29, 0, 0}},
		{"early data", 42, nil, []byte{0}},
		{"PSK modes", 45, []byte{1, 1}, []byte{0}},
		{"pre shared key", 41, []byte{0, 7, 0, 1, 1, 0, 0, 0, 0, 0, 2, 1, 1}, []byte{0, 1, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			good := helloHandshake(append(helloSNI(helloTestHost), helloExtension(tc.kind, tc.good)...))[4:]
			if got := parseClientHello(good); !got.valid {
				t.Fatalf("valid extension rejected: %+v", got)
			}

			bad := helloHandshake(append(helloSNI(helloTestHost), helloExtension(tc.kind, tc.bad)...))[4:]
			if got := parseClientHello(bad); got.valid {
				t.Fatalf("malformed extension eligible: %+v", got)
			}

			withTrailing := helloExtension(tc.kind, append(bytes.Clone(tc.good), 0))

			trailing := helloHandshake(append(helloSNI(helloTestHost), withTrailing...))[4:]
			if got := parseClientHello(trailing); got.valid {
				t.Fatalf("trailing extension data eligible: %+v", got)
			}
		})
	}
}
