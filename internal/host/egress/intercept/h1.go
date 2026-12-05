package intercept

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxChunkLineBytes = 8 << 10

type h1ReadState uint8

const (
	h1ReadHead h1ReadState = iota
	h1ReadFixedBody
	h1ReadChunkSize
	h1ReadChunkData
	h1ReadChunkDataEnd
)

type h1GateConn struct {
	net.Conn
	reader    *bufio.Reader
	flow      Flow
	maxHeader int
	timeout   time.Duration
	onReject  func(error)

	state     h1ReadState
	remaining int64
	pending   []byte
	readErr   error
	closeOnce sync.Once
	done      chan struct{}
}

func (p *Proxy) serveH1(ctx context.Context, conn net.Conn, flow Flow) error {
	var requests handlers
	defer requests.stop()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	gate := newH1GateConn(conn, flow, p.opts.MaxHeaderBytes, p.opts.HeaderTimeout, func(error) {
		p.event(flow, "http/1.1", "deny", "invalid_request")
	})
	listener := &singleConnListener{conn: gate, done: gate.done, once: sync.Once{}}
	//nolint:exhaustruct_v5 // Only HTTP/1 options relevant to a single admitted connection are set.
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if err := ValidateAuthority(req.Host, flow.SNI, flow.Destination); err != nil {
				p.event(flow, "http/1.1", "deny", "authority_mismatch")
				writeForbidden(w)

				_ = gate.Close()

				return
			}

			p.forward(w, req, flow, "http/1.1", gate.Close)
		}),
		ReadHeaderTimeout:            p.opts.HeaderTimeout,
		IdleTimeout:                  p.opts.HeaderTimeout,
		MaxHeaderBytes:               p.opts.MaxHeaderBytes,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	server.Handler = requests.wrap(server.Handler)

	err := server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}

	return fmt.Errorf("serve HTTP/1.1: %w", err)
}

func newH1GateConn(conn net.Conn, flow Flow, maxHeader int, timeout time.Duration, onReject func(error)) *h1GateConn {
	return &h1GateConn{
		Conn:      conn,
		reader:    bufio.NewReaderSize(conn, maxHeader+1),
		flow:      flow,
		maxHeader: maxHeader,
		timeout:   timeout,
		onReject:  onReject,
		state:     h1ReadHead,
		remaining: 0,
		pending:   nil,
		readErr:   nil,
		closeOnce: sync.Once{},
		done:      make(chan struct{}),
	}
}

func (c *h1GateConn) Read(p []byte) (int, error) { //nolint:gocognit // The explicit states mirror HTTP/1 framing.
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

		switch c.state {
		case h1ReadHead:
			head, parsed, err := c.readHead()
			if err != nil {
				if len(head) == 0 {
					var netErr net.Error
					if errors.As(err, &netErr) && netErr.Timeout() {
						return 0, netErr
					}
				}

				if len(head) == 0 || !isRequestValidationError(err) {
					c.readErr = err
					continue
				}

				c.reject(err, true)

				continue
			}

			c.pending = head

			switch {
			case parsed.chunkedBody:
				c.state = h1ReadChunkSize
			case parsed.bodyLength > 0:
				c.state = h1ReadFixedBody
				c.remaining = parsed.bodyLength
			default:
				c.state = h1ReadHead
			}

		case h1ReadFixedBody:
			if c.remaining == 0 {
				c.state = h1ReadHead
				continue
			}

			limit := min(int64(len(p)), c.remaining)
			n, err := c.reader.Read(p[:limit])

			c.remaining -= int64(n)
			if c.remaining == 0 {
				c.state = h1ReadHead
			}

			if err != nil && c.remaining != 0 {
				c.readErr = err
			}

			if err != nil {
				return n, err //nolint:wrapcheck // net/http must observe net.Conn error semantics.
			}

			return n, nil

		case h1ReadChunkSize:
			line, err := c.readLine(maxChunkLineBytes)
			if err != nil {
				c.reject(errFraming, false)
				continue
			}

			size, err := parseChunkSize(line)
			if err != nil {
				c.reject(err, false)
				continue
			}

			if size == 0 {
				end, err := c.readChunkEnd(line)
				if err != nil {
					c.reject(err, false)
					continue
				}

				c.pending = end
				c.state = h1ReadHead

				continue
			}

			c.pending = line
			c.remaining = size
			c.state = h1ReadChunkData

		case h1ReadChunkData:
			limit := min(int64(len(p)), c.remaining)
			n, err := c.reader.Read(p[:limit])

			c.remaining -= int64(n)
			if c.remaining == 0 {
				c.state = h1ReadChunkDataEnd
			}

			if err != nil && c.remaining != 0 {
				c.readErr = err
			}

			if err != nil {
				return n, err //nolint:wrapcheck // net/http must observe net.Conn error semantics.
			}

			return n, nil

		case h1ReadChunkDataEnd:
			end := make([]byte, 2)
			if _, err := io.ReadFull(c.reader, end); err != nil || !bytes.Equal(end, []byte("\r\n")) {
				c.reject(errFraming, false)
				continue
			}

			c.pending = end
			c.state = h1ReadChunkSize
		}
	}
}

func (c *h1GateConn) Close() error {
	var err error

	c.closeOnce.Do(func() {
		close(c.done)
		err = c.Conn.Close()
	})

	return err //nolint:wrapcheck // Close must preserve net.Conn close semantics.
}

func (c *h1GateConn) readHead() ([]byte, h1Head, error) {
	head := make([]byte, 0, min(c.maxHeader, 4096))
	for {
		line, err := c.readLine(c.maxHeader - len(head))

		head = append(head, line...)
		if err != nil {
			return head, h1Head{}, err
		}

		if len(head) > c.maxHeader {
			return head, h1Head{}, errHeader
		}

		if bytes.Equal(line, []byte("\r\n")) {
			break
		}
	}

	parsed, err := parseH1Head(head)
	if err != nil {
		return head, h1Head{}, err
	}

	if err := ValidateAuthority(parsed.authority, c.flow.SNI, c.flow.Destination); err != nil {
		return head, h1Head{}, err
	}

	return head, parsed, nil
}

func (c *h1GateConn) readLine(limit int) ([]byte, error) {
	if limit <= 0 {
		return nil, errHeader
	}

	line := make([]byte, 0, min(limit, 256))

	for {
		fragment, err := c.reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, errHeader
		}

		line = append(line, fragment...)
		if err == nil {
			if len(line) < 2 || line[len(line)-2] != '\r' {
				return nil, errHeader
			}

			return line, nil
		}

		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err //nolint:wrapcheck // net/http must observe net.Conn error semantics.
		}
	}
}

func (c *h1GateConn) readChunkEnd(zeroLine []byte) ([]byte, error) {
	line, err := c.readLine(c.maxHeader - len(zeroLine))
	if err != nil {
		return nil, err
	}

	if !bytes.Equal(line, []byte("\r\n")) {
		return nil, errRequestTrailers
	}

	end := make([]byte, 0, len(zeroLine)+len(line))
	end = append(end, zeroLine...)
	end = append(end, line...)

	return end, nil
}

func (c *h1GateConn) reject(err error, reply bool) {
	c.onReject(err)

	if reply {
		_ = c.SetWriteDeadline(time.Now().Add(c.timeout))
		_, _ = io.WriteString(
			c.Conn,
			"HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 10\r\n"+
				"Content-Type: text/plain\r\n\r\nforbidden\n",
		)
	}

	c.readErr = err
	_ = c.Close()
}

func parseChunkSize(line []byte) (int64, error) {
	text := strings.TrimSuffix(string(line), "\r\n")

	sizeText, _, _ := strings.Cut(text, ";")
	if sizeText == "" || len(sizeText) > 16 {
		return 0, errFraming
	}

	size, err := strconv.ParseUint(sizeText, 16, 63)
	if err != nil {
		return 0, errFraming
	}

	return int64(size), nil
}

type singleConnListener struct {
	conn net.Conn
	done <-chan struct{}
	once sync.Once
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var conn net.Conn

	l.once.Do(func() {
		conn = l.conn
	})

	if conn != nil {
		return conn, nil
	}

	<-l.done

	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	return l.conn.Close() //nolint:wrapcheck // Close must preserve net.Listener close semantics.
}

func (l *singleConnListener) Addr() net.Addr {
	return l.conn.LocalAddr()
}

func writeForbidden(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, "forbidden\n")
}

func writeBadGateway(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusBadGateway)
	_, _ = io.WriteString(w, "upstream unavailable\n")
}

func isRequestValidationError(err error) bool {
	return errors.Is(err, errAuthority) ||
		errors.Is(err, errConnection) ||
		errors.Is(err, errFraming) ||
		errors.Is(err, errHeader) ||
		errors.Is(err, errMethod) ||
		errors.Is(err, errRequestTarget) ||
		errors.Is(err, errRequestTrailers) ||
		errors.Is(err, errScheme)
}
