//nolint:goconst,paralleltest // Real socket tests run serially to keep security timeouts deterministic.
package intercept

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const spikeTimeout = 5 * time.Second

type spikeObservation struct {
	host    string
	scheme  string
	header  http.Header
	trailer http.Header
	bodyErr error
}

type spikeH2Conn struct {
	conn    net.Conn
	framer  *http2.Framer
	encoder *hpack.Encoder
	block   bytes.Buffer
	seen    <-chan spikeObservation
}

func TestH2ServeConnWireVisibility(t *testing.T) {
	t.Run("missing authority reaches handler as empty", func(t *testing.T) {
		client := newSpikeH2Conn(t)
		client.writeHeaders(t, true,
			hpack.HeaderField{Name: ":method", Value: http.MethodGet},
			hpack.HeaderField{Name: ":scheme", Value: "https"},
			hpack.HeaderField{Name: ":path", Value: "/"},
		)

		got := client.observation(t)
		if got.host != "" {
			t.Fatalf("request host = %q, want empty", got.host)
		}
	})

	t.Run("regular Host remains in request headers", func(t *testing.T) {
		client := newSpikeH2Conn(t)
		client.writeHeaders(t, true,
			hpack.HeaderField{Name: ":method", Value: http.MethodGet},
			hpack.HeaderField{Name: ":scheme", Value: "https"},
			hpack.HeaderField{Name: ":authority", Value: "credential.test"},
			hpack.HeaderField{Name: ":path", Value: "/"},
			hpack.HeaderField{Name: "host", Value: "credential.test"},
		)

		got := client.observation(t)
		if got.host != "credential.test" {
			t.Errorf("request host = %q, want %q", got.host, "credential.test")
		}

		if values := got.header.Values("Host"); len(values) != 1 || values[0] != "credential.test" {
			t.Errorf("regular Host values = %q, want [credential.test]", values)
		}
	})

	t.Run("duplicate pseudo-header is rejected before handler", func(t *testing.T) {
		client := newSpikeH2Conn(t)
		client.writeHeaders(t, true,
			hpack.HeaderField{Name: ":method", Value: http.MethodGet},
			hpack.HeaderField{Name: ":scheme", Value: "https"},
			hpack.HeaderField{Name: ":authority", Value: "credential.test"},
			hpack.HeaderField{Name: ":authority", Value: "credential.test"},
			hpack.HeaderField{Name: ":path", Value: "/"},
		)

		client.wantReset(t, 1)

		select {
		case got := <-client.seen:
			t.Fatalf("handler received duplicate pseudo-header request: %+v", got)
		default:
		}
	})

	t.Run("undeclared trailers are hidden from handler", func(t *testing.T) {
		client := newSpikeH2Conn(t)
		client.writeHeaders(t, false,
			hpack.HeaderField{Name: ":method", Value: http.MethodPost},
			hpack.HeaderField{Name: ":scheme", Value: "https"},
			hpack.HeaderField{Name: ":authority", Value: "credential.test"},
			hpack.HeaderField{Name: ":path", Value: "/"},
		)
		client.writeHeaders(t, true,
			hpack.HeaderField{Name: "x-hidden-trailer", Value: "present-on-wire"},
		)

		got := client.observation(t)
		if got.bodyErr != nil {
			t.Fatalf("read request body: %v", got.bodyErr)
		}

		if len(got.trailer) != 0 {
			t.Fatalf("request trailers = %v, want none", got.trailer)
		}
	})
}

func newSpikeH2Conn(t *testing.T) *spikeH2Conn {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = listener.Close()
	})

	dialer := &net.Dialer{Timeout: spikeTimeout}

	clientConn, err := dialer.DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	serverConn, err := listener.Accept()
	if err != nil {
		_ = clientConn.Close()

		t.Fatal(err)
	}

	seen := make(chan spikeObservation, 1)
	serverDone := make(chan struct{})
	server := &http2.Server{} //nolint:staticcheck // The contract requires ServeConn on an admitted connection.
	testContext := t.Context()

	go func() {
		defer close(serverDone)

		//nolint:staticcheck // The spike must test ServeConn wire behavior.
		server.ServeConn(
			serverConn,
			&http2.ServeConnOpts{
				Context: testContext,
				Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					_, bodyErr := io.Copy(io.Discard, req.Body)
					seen <- spikeObservation{
						host:    req.Host,
						scheme:  req.URL.Scheme,
						header:  req.Header.Clone(),
						trailer: req.Trailer.Clone(),
						bodyErr: bodyErr,
					}

					w.WriteHeader(http.StatusNoContent)
				}),
			},
		)
	}()

	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()

		select {
		case <-serverDone:
		case <-time.After(spikeTimeout):
			t.Error("HTTP/2 server did not stop")
		}
	})

	if err := clientConn.SetDeadline(time.Now().Add(spikeTimeout)); err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(clientConn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}

	framer := http2.NewFramer(clientConn, clientConn)
	if err := framer.WriteSettings(); err != nil {
		t.Fatal(err)
	}

	client := &spikeH2Conn{
		conn:   clientConn,
		framer: framer,
		seen:   seen,
	}
	client.encoder = hpack.NewEncoder(&client.block)

	return client
}

func (c *spikeH2Conn) writeHeaders(t *testing.T, endStream bool, fields ...hpack.HeaderField) {
	t.Helper()

	c.block.Reset()

	for _, field := range fields {
		if err := c.encoder.WriteField(field); err != nil {
			t.Fatal(err)
		}
	}

	if err := c.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      1,
		BlockFragment: bytes.Clone(c.block.Bytes()),
		EndStream:     endStream,
		EndHeaders:    true,
	}); err != nil {
		t.Fatal(err)
	}
}

func (c *spikeH2Conn) observation(t *testing.T) spikeObservation {
	t.Helper()

	select {
	case got := <-c.seen:
		return got
	case <-time.After(spikeTimeout):
		t.Fatal("HTTP/2 handler did not receive request")
		return spikeObservation{}
	}
}

func (c *spikeH2Conn) wantReset(t *testing.T, streamID uint32) {
	t.Helper()

	for {
		frame, err := c.framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		reset, ok := frame.(*http2.RSTStreamFrame)
		if !ok || reset.StreamID != streamID {
			continue
		}

		if reset.ErrCode != http2.ErrCodeProtocol {
			t.Fatalf("reset code = %v, want %v", reset.ErrCode, http2.ErrCodeProtocol)
		}

		return
	}
}
