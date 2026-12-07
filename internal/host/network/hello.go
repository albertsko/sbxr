package network

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const helloCaptureLimit = 64 * 1024

type clientHello struct {
	host  string
	ech   bool
	valid bool
}

type helloReplay struct {
	net.Conn
	readMu   sync.Mutex
	captured *bytes.Reader
	eof      bool
}

func (r *helloReplay) Read(p []byte) (int, error) {
	r.readMu.Lock()
	defer r.readMu.Unlock()

	if r.captured != nil && r.captured.Len() > 0 {
		n, err := r.captured.Read(p)
		if r.captured.Len() == 0 {
			r.captured = nil
		}

		return n, err //nolint:wrapcheck // Preserve net.Conn read errors.
	}

	r.captured = nil

	if r.eof {
		return 0, io.EOF
	}

	return r.Conn.Read(p) //nolint:wrapcheck // Preserve net.Conn read errors.
}

func (r *helloReplay) CloseWrite() error {
	if conn, ok := r.Conn.(interface{ CloseWrite() error }); ok {
		return conn.CloseWrite() //nolint:wrapcheck // Preserve the underlying stream's half-close result.
	}

	return nil
}

func peekClientHello(conn net.Conn) (net.Conn, clientHello, error) {
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return conn, clientHello{}, fmt.Errorf("set ClientHello inspection deadline: %w", err)
	}

	captured, hello, readErr := captureClientHello(conn)

	replay := &helloReplay{
		Conn:     conn,
		readMu:   sync.Mutex{},
		captured: bytes.NewReader(captured),
		eof:      errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF),
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return replay, clientHello{}, fmt.Errorf("clear ClientHello inspection deadline: %w", err)
	}

	var timeout net.Error
	if readErr == nil || replay.eof || errors.As(readErr, &timeout) && timeout.Timeout() {
		return replay, hello, nil
	}

	return replay, clientHello{}, fmt.Errorf("inspect ClientHello: %w", readErr)
}

func captureClientHello(conn io.Reader) ([]byte, clientHello, error) {
	captured := make([]byte, 0, helloCaptureLimit)

	handshake := make([]byte, 0, helloCaptureLimit)
	for len(captured)+5 <= helloCaptureLimit {
		start := len(captured)
		captured = captured[:start+5]
		n, err := io.ReadFull(conn, captured[start:])

		captured = captured[:start+n]
		if err != nil {
			return captured, clientHello{}, fmt.Errorf("read TLS record: %w", err)
		}

		header := captured[start:]

		size := int(binary.BigEndian.Uint16(header[3:]))
		if header[0] != 22 || header[1] != 3 || header[2] > 3 || size == 0 || size > 16384 ||
			len(captured)+size > helloCaptureLimit {
			return captured, clientHello{}, nil
		}

		start = len(captured)
		captured = captured[:start+size]
		n, err = io.ReadFull(conn, captured[start:])

		captured = captured[:start+n]
		if err != nil {
			return captured, clientHello{}, fmt.Errorf("read TLS record: %w", err)
		}

		handshake = append(handshake, captured[start:]...)
		if len(handshake) < 4 {
			continue
		}

		length := int(handshake[1])<<16 | int(handshake[2])<<8 | int(handshake[3])
		if handshake[0] != 1 || length > helloCaptureLimit-4 {
			return captured, clientHello{}, nil
		}

		if len(handshake) >= 4+length {
			return captured, parseClientHello(handshake[4 : 4+length]), nil
		}
	}

	return captured, clientHello{}, nil
}

type helloCursor struct {
	data []byte
	bad  bool
}

func (c *helloCursor) take(n int) []byte {
	if n > len(c.data) {
		c.bad = true
		return nil
	}

	value := c.data[:n]
	c.data = c.data[n:]

	return value
}

func (c *helloCursor) vector(width int) []byte {
	prefix := c.take(width)
	if c.bad {
		return nil
	}

	length := 0
	for _, b := range prefix {
		length = length<<8 | int(b)
	}

	return c.take(length)
}

func parseClientHello(body []byte) clientHello {
	c := helloCursor{data: body, bad: false}
	version := c.take(2)
	c.take(32)
	session := c.vector(1)
	ciphers := c.vector(2)

	compression := c.vector(1)
	if c.bad || len(version) != 2 || version[0] != 3 || version[1] > 3 || len(session) > 32 || len(ciphers) == 0 ||
		len(ciphers)%2 != 0 ||
		!bytes.Contains(compression, []byte{0}) {
		return clientHello{}
	}

	extensions := c.vector(2)
	if c.bad || len(c.data) != 0 {
		return clientHello{}
	}

	return parseHelloExtensions(extensions)
}

func parseHelloExtensions(data []byte) clientHello {
	c := helloCursor{data: data, bad: false}
	seen := make(map[uint16]bool)
	hello := clientHello{}

	for len(c.data) > 0 {
		kind := c.take(2)

		value := c.vector(2)
		if c.bad {
			return clientHello{}
		}

		extension := binary.BigEndian.Uint16(kind)
		if seen[extension] {
			return clientHello{}
		}

		seen[extension] = true
		switch extension {
		case 0:
			host, ok := parseHelloServerName(value)
			if !ok {
				return clientHello{}
			}

			hello.host = host
		case 0xfe0d:
			hello.ech = true
		default:
			if !validHelloExtension(extension, value) || extension == 41 && len(c.data) != 0 {
				return clientHello{}
			}
		}
	}

	hello.valid = hello.host != "" && !hello.ech

	return hello
}

func parseHelloServerName(data []byte) (string, bool) {
	outer := helloCursor{data: data, bad: false}

	names := outer.vector(2)
	if outer.bad || len(outer.data) != 0 {
		return "", false
	}

	c := helloCursor{data: names, bad: false}
	kind := c.take(1)

	name := c.vector(2)
	if c.bad || len(c.data) != 0 || kind[0] != 0 || !certificateHost(string(name)) {
		return "", false
	}

	return string(name), true
}

// validHelloExtension checks the framing consumed by crypto/tls before interception.
// Session tickets, QUIC parameters, ECH, and unknown extensions remain opaque.
func validHelloExtension(kind uint16, data []byte) bool {
	c := helloCursor{data: data, bad: false}

	switch kind {
	case 5: // status_request
		c.take(1)

		responders := helloCursor{data: c.vector(2), bad: false}
		for len(responders.data) > 0 && !responders.bad {
			responders.vector(2)
		}

		if responders.bad {
			return false
		}

		c.vector(2)
	case 10, 13, 50: // supported_groups and signature algorithm lists
		values := c.vector(2)
		if len(values) == 0 || len(values)%2 != 0 {
			return false
		}
	case 11, 45: // ec_point_formats and psk_key_exchange_modes
		if len(c.vector(1)) == 0 {
			return false
		}
	case 0xff01: // renegotiation_info
		c.vector(1)
	case 18, 23, 42: // signed_certificate_timestamp, extended_master_secret, early_data
	case 16: // ALPN
		if !validHelloProtocolList(c.vector(2)) {
			return false
		}
	case 43: // supported_versions
		versions := c.vector(1)
		if len(versions) == 0 || len(versions)%2 != 0 {
			return false
		}
	case 44: // cookie
		if len(c.vector(2)) == 0 {
			return false
		}
	case 51: // key_share
		if !validHelloKeyShares(c.vector(2)) {
			return false
		}
	case 41: // pre_shared_key
		if !validHelloPSK(c.vector(2), c.vector(2)) {
			return false
		}
	default:
		return true
	}

	return !c.bad && len(c.data) == 0
}

func validHelloProtocolList(data []byte) bool {
	if len(data) == 0 {
		return false
	}

	c := helloCursor{data: data, bad: false}
	for len(c.data) > 0 && !c.bad {
		if len(c.vector(1)) == 0 {
			return false
		}
	}

	return !c.bad
}

func validHelloKeyShares(data []byte) bool {
	c := helloCursor{data: data, bad: false}
	for len(c.data) > 0 && !c.bad {
		c.take(2)

		if len(c.vector(2)) == 0 {
			return false
		}
	}

	return !c.bad
}

func validHelloPSK(identities, binders []byte) bool {
	c := helloCursor{data: identities, bad: false}
	identityCount := 0

	for len(c.data) > 0 && !c.bad {
		if len(c.vector(2)) == 0 {
			return false
		}

		c.take(4)

		identityCount++
	}

	if c.bad || identityCount == 0 {
		return false
	}

	c = helloCursor{data: binders, bad: false}
	binderCount := 0

	for len(c.data) > 0 && !c.bad {
		if len(c.vector(1)) == 0 {
			return false
		}

		binderCount++
	}

	return !c.bad && identityCount == binderCount
}
