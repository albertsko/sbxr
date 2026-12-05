//nolint:goconst,paralleltest // Wire corpus literals stay readable and real socket tests run serially.
package intercept

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const maxGateFuzzInputBytes = 256 << 10

type h2GateSeed struct {
	name         string
	frames       []byte
	wantRequests int
}

type h2SeedBuilder struct {
	wire    bytes.Buffer
	block   bytes.Buffer
	framer  *http2.Framer
	encoder *hpack.Encoder
}

type h2GateObservation struct {
	host    string
	header  http.Header
	trailer http.Header
}

func FuzzH2FrameGate(f *testing.F) {
	for _, seed := range h2GateCorpus() {
		f.Add(seed.frames)
	}

	f.Fuzz(func(t *testing.T, frames []byte) {
		if len(frames) > maxGateFuzzInputBytes {
			return
		}

		gate := newFuzzH2Gate(frames)
		previousStream := uint32(0)

		for range len(frames)/h2FrameHeaderBytes + 1 {
			validated, err := gate.readValidatedFrame()
			if err != nil {
				return
			}

			if len(validated.raw) > maxH2BufferedHeaderBytes(maxRequestHeaderBytes) {
				t.Fatalf(
					"released frame bytes = %d, limit = %d",
					len(validated.raw),
					maxH2BufferedHeaderBytes(maxRequestHeaderBytes),
				)
			}

			if validated.request == nil {
				continue
			}

			if validated.streamID <= previousStream || validated.streamID%2 == 0 {
				t.Fatalf("released request stream = %d after %d", validated.streamID, previousStream)
			}

			previousStream = validated.streamID

			meta := validated.request
			if decoded := decodedH2MetaBytes(*meta); decoded > maxRequestHeaderBytes {
				t.Fatalf("released decoded header bytes = %d, limit = %d", decoded, maxRequestHeaderBytes)
			}

			if meta.authority == "" {
				t.Fatal("released request with missing :authority")
			}

			if hasHeader(meta.header, "Host") {
				t.Fatal("released request with regular Host")
			}

			if hasHeader(meta.header, "Trailer") {
				t.Fatal("released request with trailer declaration")
			}

			if err := validateH2Meta(*meta, "credential.test", testDestination); err != nil {
				t.Fatalf("released invalid request metadata: %v", err)
			}
		}

		t.Fatal("frame gate did not terminate after consuming the input")
	})
}

func FuzzH1ChunkGate(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte("0\r\n\r\n"),
		[]byte("1\r\na\r\n0\r\n\r\n"),
		[]byte("a;extension=value\r\n0123456789\r\n0\r\n\r\n"),
		[]byte("1\r\na\r\n0\r\nX-Trailer: rejected\r\n\r\n"),
		[]byte("not-hex\r\n"),
		[]byte("2\r\na\r\n"),
		[]byte(strings.Repeat("f", maxChunkLineBytes) + "\r\n"),
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > maxGateFuzzInputBytes {
			return
		}

		conn := newFuzzMemoryConn(body)
		gate := newH1GateConn(conn, Flow{}, maxRequestHeaderBytes, defaultHeaderTimeout, func(error) {})
		gate.state = h1ReadChunkSize

		buffer := make([]byte, 4096)
		released := 0

		for range len(body) + 1 {
			n, err := gate.Read(buffer)
			if n < 0 || n > len(buffer) {
				t.Fatalf("Read returned invalid byte count %d", n)
			}

			released += n
			if released > len(body) {
				t.Fatalf("released bytes = %d, input bytes = %d", released, len(body))
			}

			if len(gate.pending) > maxChunkLineBytes+2 {
				t.Fatalf("pending chunk bytes = %d, limit = %d", len(gate.pending), maxChunkLineBytes+2)
			}

			if err != nil {
				return
			}

			if gate.state == h1ReadHead && len(gate.pending) == 0 {
				return
			}

			if n == 0 {
				t.Fatal("chunk gate made no progress")
			}
		}

		t.Fatal("chunk gate did not terminate after consuming the input")
	})
}

func TestH2FrameGateDifferentialInvariant(t *testing.T) {
	for _, seed := range h2GateCorpus() {
		t.Run(seed.name, func(t *testing.T) {
			released := releasedH2Frames(t, seed.frames)
			observations := serveReleasedH2Frames(t, released, seed.wantRequests)

			if len(observations) != seed.wantRequests {
				t.Fatalf("handler requests = %d, want %d", len(observations), seed.wantRequests)
			}

			for _, observation := range observations {
				if observation.host == "" {
					t.Fatal("handler received request with missing :authority")
				}

				if hasHeader(observation.header, "Host") {
					t.Fatal("handler received request with regular Host")
				}

				if len(observation.trailer) != 0 {
					t.Fatalf("handler received request trailers: %v", observation.trailer)
				}
			}
		})
	}
}

func newFuzzH2Gate(frames []byte) *h2GateConn {
	return newH2Gate(
		bufio.NewReaderSize(bytes.NewReader(frames), h2DefaultFrameSize+h2FrameHeaderBytes),
		Flow{SNI: "credential.test", Destination: testDestination},
		maxRequestHeaderBytes,
		defaultHeaderTimeout,
		func(error) {},
	)
}

func h2GateCorpus() []h2GateSeed {
	seeds := make([]h2GateSeed, 0, 8)

	valid := newH2SeedBuilder()
	valid.headers(1, true, validH2Fields("/valid"))
	seeds = append(seeds, h2GateSeed{name: "valid request", frames: valid.bytes(), wantRequests: 1})

	trailing := newH2SeedBuilder()
	trailing.headers(1, false, validH2Fields("/trailers"))
	trailing.headers(1, true, []hpack.HeaderField{{Name: "x-trailer", Value: "rejected"}})
	seeds = append(seeds, h2GateSeed{name: "trailing HEADERS", frames: trailing.bytes(), wantRequests: 1})

	continued := newH2SeedBuilder()
	continued.splitHeaders(1, true, validH2Fields("/continued"))
	seeds = append(seeds, h2GateSeed{name: "CONTINUATION split", frames: continued.bytes(), wantRequests: 1})

	dynamic := newH2SeedBuilder()
	dynamic.encoder.SetMaxDynamicTableSize(256)
	dynamic.headers(1, true, append(validH2Fields("/dynamic-one"), hpack.HeaderField{Name: "x-dynamic", Value: "one"}))
	dynamic.encoder.SetMaxDynamicTableSize(128)
	dynamic.headers(3, true, append(validH2Fields("/dynamic-two"), hpack.HeaderField{Name: "x-dynamic", Value: "two"}))
	seeds = append(seeds, h2GateSeed{name: "dynamic table size updates", frames: dynamic.bytes(), wantRequests: 2})

	padded := newH2SeedBuilder()
	padded.paddedPriorityHeaders(1, true, validH2Fields("/padded"))
	seeds = append(seeds, h2GateSeed{name: "PADDED and PRIORITY", frames: padded.bytes(), wantRequests: 1})

	oversized := newH2SeedBuilder()

	fields := validH2Fields("/oversized")
	for range 1800 {
		fields = append(fields, hpack.HeaderField{Name: "x-list", Value: "value"})
	}

	oversized.fragmentedHeaders(1, true, fields)
	seeds = append(seeds, h2GateSeed{name: "oversized header list", frames: oversized.bytes(), wantRequests: 0})

	regularHost := newH2SeedBuilder()
	regularHost.headers(
		1,
		true,
		append(validH2Fields("/host"), hpack.HeaderField{Name: "host", Value: "credential.test"}),
	)
	seeds = append(seeds, h2GateSeed{name: "regular Host", frames: regularHost.bytes(), wantRequests: 0})

	missingAuthority := newH2SeedBuilder()
	missingAuthority.headers(1, true, []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":path", Value: "/missing-authority"},
	})
	seeds = append(seeds, h2GateSeed{name: "missing authority", frames: missingAuthority.bytes(), wantRequests: 0})

	return seeds
}

func newH2SeedBuilder() *h2SeedBuilder {
	builder := &h2SeedBuilder{}
	builder.framer = http2.NewFramer(&builder.wire, nil)

	builder.encoder = hpack.NewEncoder(&builder.block)
	if err := builder.framer.WriteSettings(); err != nil {
		panic(err)
	}

	return builder
}

func (b *h2SeedBuilder) headers(streamID uint32, endStream bool, fields []hpack.HeaderField) {
	block := b.encode(fields)
	if err := b.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: block,
		EndStream:     endStream,
		EndHeaders:    true,
	}); err != nil {
		panic(err)
	}
}

func (b *h2SeedBuilder) splitHeaders(streamID uint32, endStream bool, fields []hpack.HeaderField) {
	block := b.encode(fields)

	split := len(block) / 2
	if split == 0 {
		split = 1
	}

	if err := b.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: block[:split],
		EndStream:     endStream,
		EndHeaders:    false,
	}); err != nil {
		panic(err)
	}

	if err := b.framer.WriteContinuation(streamID, true, block[split:]); err != nil {
		panic(err)
	}
}

func (b *h2SeedBuilder) paddedPriorityHeaders(streamID uint32, endStream bool, fields []hpack.HeaderField) {
	block := b.encode(fields)
	if err := b.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: block,
		EndStream:     endStream,
		EndHeaders:    true,
		PadLength:     7,
		Priority: http2.PriorityParam{
			StreamDep: 0,
			Exclusive: false,
			Weight:    15,
		},
	}); err != nil {
		panic(err)
	}
}

func (b *h2SeedBuilder) fragmentedHeaders(streamID uint32, endStream bool, fields []hpack.HeaderField) {
	block := b.encode(fields)

	first := min(len(block), h2DefaultFrameSize)
	if err := b.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:      streamID,
		BlockFragment: block[:first],
		EndStream:     endStream,
		EndHeaders:    first == len(block),
	}); err != nil {
		panic(err)
	}

	block = block[first:]
	for len(block) > 0 {
		size := min(len(block), h2DefaultFrameSize)
		if err := b.framer.WriteContinuation(streamID, size == len(block), block[:size]); err != nil {
			panic(err)
		}

		block = block[size:]
	}
}

func (b *h2SeedBuilder) encode(fields []hpack.HeaderField) []byte {
	b.block.Reset()

	for _, field := range fields {
		if err := b.encoder.WriteField(field); err != nil {
			panic(err)
		}
	}

	return bytes.Clone(b.block.Bytes())
}

func (b *h2SeedBuilder) bytes() []byte {
	return bytes.Clone(b.wire.Bytes())
}

func validH2Fields(path string) []hpack.HeaderField {
	return []hpack.HeaderField{
		{Name: ":method", Value: http.MethodGet},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "credential.test"},
		{Name: ":path", Value: path},
	}
}

func decodedH2MetaBytes(meta h2RequestMeta) uint64 {
	fields := []hpack.HeaderField{
		{Name: ":method", Value: meta.method},
		{Name: ":scheme", Value: meta.scheme},
		{Name: ":authority", Value: meta.authority},
		{Name: ":path", Value: meta.path},
	}
	if meta.protocol != "" {
		fields = append(fields, hpack.HeaderField{Name: ":protocol", Value: meta.protocol})
	}

	var size uint64
	for _, field := range fields {
		size += uint64(field.Size())
	}

	for name, values := range meta.header {
		for _, value := range values {
			size += uint64(hpack.HeaderField{Name: name, Value: value}.Size())
		}
	}

	return size
}

func releasedH2Frames(t *testing.T, input []byte) []byte {
	t.Helper()

	gate := newFuzzH2Gate(input)

	var released bytes.Buffer

	for range len(input)/h2FrameHeaderBytes + 1 {
		validated, err := gate.readValidatedFrame()
		if err != nil {
			return released.Bytes()
		}

		if _, err := released.Write(validated.raw); err != nil {
			t.Fatal(err)
		}
	}

	t.Fatal("frame gate did not terminate after consuming deterministic input")

	return nil
}

func serveReleasedH2Frames(t *testing.T, frames []byte, wantRequests int) []h2GateObservation {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = listener.Close()
	})

	client, err := (&net.Dialer{Timeout: spikeTimeout}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = client.Close()
	})

	serverConn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = serverConn.Close()
	})

	observed := make(chan h2GateObservation, defaultMaxStreams)
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		observed <- h2GateObservation{
			host:    req.Host,
			header:  req.Header.Clone(),
			trailer: req.Trailer.Clone(),
		}

		w.WriteHeader(http.StatusNoContent)
	})

	serverDone := make(chan struct{})
	testContext := t.Context()

	go func() {
		defer close(serverDone)

		//nolint:staticcheck // The contract requires ServeConn on an admitted connection.
		server := &http2.Server{MaxConcurrentStreams: defaultMaxStreams}
		//nolint:staticcheck // The differential test must feed released bytes to ServeConn.
		server.ServeConn(serverConn, &http2.ServeConnOpts{
			Context: testContext,
			Handler: handler,
		})
	}()

	if _, err := io.WriteString(client, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}

	if _, err := client.Write(frames); err != nil {
		t.Fatal(err)
	}

	observations := make([]h2GateObservation, 0, wantRequests)
	for len(observations) < wantRequests {
		select {
		case observation := <-observed:
			observations = append(observations, observation)
		case <-time.After(spikeTimeout):
			t.Fatalf("handler requests = %d, want %d before closing input", len(observations), wantRequests)
		}
	}

	tcpClient, ok := client.(*net.TCPConn)
	if !ok {
		t.Fatal("loopback dial did not return a TCP connection")
	}

	if err := tcpClient.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-serverDone:
	case <-time.After(spikeTimeout):
		t.Fatal("ServeConn did not finish after released input")
	}

	for {
		select {
		case observation := <-observed:
			observations = append(observations, observation)
		default:
			return observations
		}
	}
}

type fuzzMemoryConn struct {
	reader *bytes.Reader
	closed bool
}

func newFuzzMemoryConn(input []byte) *fuzzMemoryConn {
	return &fuzzMemoryConn{reader: bytes.NewReader(input)}
}

func (c *fuzzMemoryConn) Read(buffer []byte) (int, error) {
	if c.closed {
		return 0, net.ErrClosed
	}

	return c.reader.Read(buffer) //nolint:wrapcheck // The adapter preserves net.Conn read semantics.
}

func (c *fuzzMemoryConn) Write(buffer []byte) (int, error) {
	if c.closed {
		return 0, net.ErrClosed
	}

	return len(buffer), nil
}

func (c *fuzzMemoryConn) Close() error {
	c.closed = true

	return nil
}

func (*fuzzMemoryConn) LocalAddr() net.Addr {
	return fuzzAddress("local")
}

func (*fuzzMemoryConn) RemoteAddr() net.Addr {
	return fuzzAddress("remote")
}

func (*fuzzMemoryConn) SetDeadline(time.Time) error {
	return nil
}

func (*fuzzMemoryConn) SetReadDeadline(time.Time) error {
	return nil
}

func (*fuzzMemoryConn) SetWriteDeadline(time.Time) error {
	return nil
}

type fuzzAddress string

func (fuzzAddress) Network() string {
	return "fuzz"
}

func (a fuzzAddress) String() string {
	return string(a)
}

var (
	_ net.Conn = (*fuzzMemoryConn)(nil)
	_ net.Addr = fuzzAddress("")
)
