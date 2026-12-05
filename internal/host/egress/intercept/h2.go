package intercept

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

const (
	h2FrameHeaderBytes = 9
	h2DefaultFrameSize = 16 << 10
	h2MaxHeaderFrames  = 32
)

type h2GateConn struct {
	net.Conn
	reader    *bufio.Reader
	decoder   *hpack.Decoder
	flow      Flow
	maxHeader int
	timeout   time.Duration
	onReject  func(error)

	preface   bool
	maxStream uint32
	pending   []byte
	readErr   error
	closeOnce sync.Once
}

type h2RawFrame struct {
	raw       []byte
	frameType byte
	flags     byte
	streamID  uint32
	payload   []byte
}

type h2RequestMeta struct {
	method    string
	scheme    string
	authority string
	path      string
	protocol  string
	header    http.Header
}

type h2ValidatedFrame struct {
	raw      []byte
	streamID uint32
	request  *h2RequestMeta
}

func (p *Proxy) serveH2(ctx context.Context, conn net.Conn, flow Flow) error {
	var requests handlers
	defer requests.stop()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	gate := newH2GateConn(conn, flow, p.opts.MaxHeaderBytes, p.opts.HeaderTimeout, func(error) {
		p.event(flow, "h2", "deny", "invalid_request")
	})
	//nolint:staticcheck,exhaustruct_v5 // ServeConn is required for the admitted HTTP/2 connection.
	server := &http2.Server{
		MaxConcurrentStreams: uint32(p.opts.MaxStreams), //nolint:gosec,staticcheck // Options cap this value at 32.
		MaxReadFrameSize:     h2DefaultFrameSize,        //nolint:staticcheck // Contract fixes the frame bound.
	}
	//nolint:exhaustruct_v5 // ServeConn uses only the configured handler and request limits.
	base := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if err := validateH2Request(req, flow); err != nil {
				p.event(flow, "h2", "deny", "authority_mismatch")
				writeForbidden(w)
				_ = http.NewResponseController(w).Flush()
				_ = gate.Close()

				return
			}

			p.forward(w, req, flow, "h2", gate.Close)
		}),
		ReadHeaderTimeout: p.opts.HeaderTimeout,
		MaxHeaderBytes:    p.opts.MaxHeaderBytes,
		ErrorLog:          log.New(io.Discard, "", 0),
	}

	//nolint:staticcheck,exhaustruct_v5 // ServeConn is required for an already-admitted connection.
	server.ServeConn(gate, &http2.ServeConnOpts{
		Context:    ctx,
		BaseConfig: base,
		Handler:    requests.wrap(base.Handler),
	})

	return nil
}

func newH2GateConn(conn net.Conn, flow Flow, maxHeader int, timeout time.Duration, onReject func(error)) *h2GateConn {
	gate := newH2Gate(
		bufio.NewReaderSize(conn, h2DefaultFrameSize+h2FrameHeaderBytes),
		flow,
		maxHeader,
		timeout,
		onReject,
	)
	gate.Conn = conn

	return gate
}

func newH2Gate(
	reader *bufio.Reader,
	flow Flow,
	maxHeader int,
	timeout time.Duration,
	onReject func(error),
) *h2GateConn {
	gate := &h2GateConn{
		Conn:      nil,
		reader:    reader,
		flow:      flow,
		maxHeader: maxHeader,
		timeout:   timeout,
		onReject:  onReject,
		decoder:   nil,
		preface:   false,
		maxStream: 0,
		pending:   nil,
		readErr:   nil,
		closeOnce: sync.Once{},
	}
	gate.decoder = hpack.NewDecoder(uint32(maxHeader), nil) //nolint:gosec // Options cap this value at 64 KiB.
	gate.decoder.SetMaxStringLength(maxHeader)

	return gate
}

func (c *h2GateConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	for {
		if len(c.pending) > 0 {
			n := copy(p, c.pending)
			c.pending = c.pending[n:]

			return n, nil
		}

		if c.readErr != nil {
			return 0, c.readErr
		}

		if !c.preface {
			if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
				c.readErr = err
				continue
			}

			preface := make([]byte, len(http2.ClientPreface))
			if _, err := io.ReadFull(c.reader, preface); err != nil {
				c.readErr = err
				continue
			}

			if err := c.SetReadDeadline(time.Time{}); err != nil {
				c.readErr = err
				continue
			}

			if string(preface) != http2.ClientPreface {
				c.reject(errHeader)
				continue
			}

			c.preface = true
			c.pending = preface

			continue
		}

		raw, err := c.readFrameBlock()
		if err != nil {
			c.reject(err)
			continue
		}

		c.pending = raw
	}
}

func (c *h2GateConn) Close() error {
	var err error

	c.closeOnce.Do(func() {
		err = c.Conn.Close()
	})

	return err //nolint:wrapcheck // Close must preserve net.Conn close semantics.
}

func (c *h2GateConn) readFrameBlock() ([]byte, error) {
	if err := c.SetReadDeadline(time.Now().Add(c.timeout)); err != nil {
		return nil, fmt.Errorf("set HTTP/2 frame deadline: %w", err)
	}
	defer func() {
		_ = c.SetReadDeadline(time.Time{})
	}()

	validated, err := c.readValidatedFrame()
	if err != nil {
		return nil, err
	}

	return validated.raw, nil
}

func (c *h2GateConn) readValidatedFrame() (h2ValidatedFrame, error) {
	frame, err := c.readRawFrame()
	if err != nil {
		return h2ValidatedFrame{}, err
	}

	if frame.frameType != byte(http2.FrameHeaders) {
		return h2ValidatedFrame{
			raw:      frame.raw,
			streamID: 0,
			request:  nil,
		}, nil
	}

	if frame.streamID == 0 || frame.streamID%2 == 0 || frame.streamID <= c.maxStream {
		return h2ValidatedFrame{}, errRequestTrailers
	}

	raw := bytes.Clone(frame.raw)
	if len(raw) > maxH2BufferedHeaderBytes(c.maxHeader) {
		return h2ValidatedFrame{}, errHeader
	}

	block, err := headerBlockFragment(frame)
	if err != nil {
		return h2ValidatedFrame{}, err
	}

	compressedBytes := len(block)
	if compressedBytes > c.maxHeader {
		return h2ValidatedFrame{}, errHeader
	}

	headerFrames := 1

	for frame.flags&byte(http2.FlagHeadersEndHeaders) == 0 {
		continuation, err := c.readRawFrame()
		if err != nil {
			return h2ValidatedFrame{}, err
		}

		headerFrames++
		if headerFrames > h2MaxHeaderFrames {
			return h2ValidatedFrame{}, errHeader
		}

		if continuation.frameType != byte(http2.FrameContinuation) || continuation.streamID != frame.streamID {
			return h2ValidatedFrame{}, errHeader
		}

		compressedBytes += len(continuation.payload)
		if compressedBytes > c.maxHeader {
			return h2ValidatedFrame{}, errHeader
		}

		if len(raw)+len(continuation.raw) > maxH2BufferedHeaderBytes(c.maxHeader) {
			return h2ValidatedFrame{}, errHeader
		}

		raw = append(raw, continuation.raw...)
		block = append(block, continuation.payload...)
		frame = continuation
	}

	meta, err := c.decodeRequest(block)
	if err != nil {
		return h2ValidatedFrame{}, err
	}

	if err := validateH2Meta(meta, c.flow.SNI, c.flow.Destination); err != nil {
		return h2ValidatedFrame{}, err
	}

	c.maxStream = frame.streamID

	return h2ValidatedFrame{
		raw:      raw,
		streamID: frame.streamID,
		request:  &meta,
	}, nil
}

func maxH2BufferedHeaderBytes(maxHeader int) int {
	return maxHeader + h2DefaultFrameSize + h2MaxHeaderFrames*h2FrameHeaderBytes
}

func (c *h2GateConn) readRawFrame() (h2RawFrame, error) {
	header := make([]byte, h2FrameHeaderBytes)
	if _, err := io.ReadFull(c.reader, header); err != nil {
		return h2RawFrame{}, fmt.Errorf("read HTTP/2 frame header: %w", err)
	}

	length := int(header[0])<<16 | int(header[1])<<8 | int(header[2])
	if length > h2DefaultFrameSize {
		return h2RawFrame{}, errHeader
	}

	payload := make([]byte, length)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return h2RawFrame{}, fmt.Errorf("read HTTP/2 frame payload: %w", err)
	}

	raw := make([]byte, 0, h2FrameHeaderBytes+length)
	raw = append(raw, header...)
	raw = append(raw, payload...)

	return h2RawFrame{
		raw:       raw,
		frameType: header[3],
		flags:     header[4],
		streamID:  binary.BigEndian.Uint32(header[5:9]) & 0x7fffffff,
		payload:   payload,
	}, nil
}

func headerBlockFragment(frame h2RawFrame) ([]byte, error) {
	payload := frame.payload
	padding := 0

	if frame.flags&byte(http2.FlagHeadersPadded) != 0 {
		if len(payload) == 0 {
			return nil, errHeader
		}

		padding = int(payload[0])
		payload = payload[1:]
	}

	if frame.flags&byte(http2.FlagHeadersPriority) != 0 {
		if len(payload) < 5 {
			return nil, errHeader
		}

		payload = payload[5:]
	}

	if padding > len(payload) {
		return nil, errHeader
	}

	return bytes.Clone(payload[:len(payload)-padding]), nil
}

func (c *h2GateConn) decodeRequest(block []byte) (h2RequestMeta, error) {
	meta := h2RequestMeta{
		method:    "",
		scheme:    "",
		authority: "",
		path:      "",
		protocol:  "",
		header:    make(http.Header),
	}
	pseudos := make(map[string]struct{}, 5)
	regular := false
	decodedBytes := uint32(0)

	var decodeErr error

	c.decoder.SetEmitEnabled(true)
	c.decoder.SetEmitFunc(func(field hpack.HeaderField) {
		if decodeErr != nil {
			return
		}

		if field.Size() > uint32(c.maxHeader)-decodedBytes { //nolint:gosec // Options cap this value at 64 KiB.
			decodeErr = errHeader
			return
		}

		decodedBytes += field.Size()

		if strings.HasPrefix(field.Name, ":") {
			if regular {
				decodeErr = errHeader
				return
			}

			if _, exists := pseudos[field.Name]; exists {
				decodeErr = errHeader
				return
			}

			pseudos[field.Name] = struct{}{}
			switch field.Name {
			case ":method":
				meta.method = field.Value
			case ":scheme":
				meta.scheme = field.Value
			case ":authority":
				meta.authority = field.Value
			case ":path":
				meta.path = field.Value
			case ":protocol":
				meta.protocol = field.Value
			default:
				decodeErr = errHeader
			}

			return
		}

		regular = true

		if field.Name != strings.ToLower(field.Name) ||
			!httpguts.ValidHeaderFieldName(field.Name) ||
			!httpguts.ValidHeaderFieldValue(field.Value) {
			decodeErr = errHeader
			return
		}

		meta.header.Add(field.Name, field.Value)
	})

	if _, err := c.decoder.Write(block); err != nil {
		return h2RequestMeta{}, errHeader
	}

	if err := c.decoder.Close(); err != nil {
		return h2RequestMeta{}, errHeader
	}

	if decodeErr != nil {
		return h2RequestMeta{}, decodeErr
	}

	return meta, nil
}

func validateH2Meta(meta h2RequestMeta, sni string, destination netip.AddrPort) error {
	if meta.method == "" || meta.method == http.MethodConnect || meta.protocol != "" {
		return errMethod
	}

	if err := validateOriginTarget(meta.path); err != nil {
		return err
	}

	if err := ValidateH2(meta.authority, meta.scheme, meta.header, sni, destination); err != nil {
		return err
	}

	if hasHeader(meta.header, "Connection") ||
		hasHeader(meta.header, "Proxy-Connection") ||
		hasHeader(meta.header, "Keep-Alive") ||
		hasHeader(meta.header, "Transfer-Encoding") {
		return errConnection
	}

	return nil
}

func validateH2Request(req *http.Request, flow Flow) error {
	if req.Method == http.MethodConnect || req.URL == nil {
		return errMethod
	}

	if err := validateOriginTarget(req.URL.RequestURI()); err != nil {
		return err
	}

	if len(req.Trailer) != 0 {
		return errRequestTrailers
	}

	return ValidateH2(req.Host, "https", req.Header, flow.SNI, flow.Destination)
}

func (c *h2GateConn) reject(err error) {
	c.onReject(err)
	c.readErr = err
	_ = c.Close()
}
