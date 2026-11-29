package classify

import "encoding/binary"

const (
	tlsRecordHeaderSize = 5
	tlsHandshakeRecord  = 22
	clientHelloType     = 1
	extensionServerName = 0
	extensionECH        = 0xfe0d
)

// ClientHelloSNI returns the outer SNI and whether the ClientHello contains ECH.
func ClientHelloSNI(b []byte) (name string, ech bool, err error) {
	if len(b) == 0 {
		return "", false, ErrIncomplete
	}

	input := b
	limited := false

	if len(input) > maxInputSize {
		input = input[:maxInputSize]
		limited = true
	}

	handshake := make([]byte, 0, min(len(input), maxInputSize))
	offset := 0
	helloSize := 0

	for {
		if offset == len(input) {
			return "", false, incompleteTLS(limited)
		}

		if input[offset] != tlsHandshakeRecord {
			return "", false, ErrNotTLS
		}

		if len(input)-offset < tlsRecordHeaderSize {
			return "", false, incompleteTLS(limited)
		}

		if input[offset+1] != 3 || input[offset+2] > 4 {
			return "", false, ErrNotTLS
		}

		recordSize := int(binary.BigEndian.Uint16(input[offset+3 : offset+5]))

		recordEnd := offset + tlsRecordHeaderSize + recordSize
		if recordEnd > len(input) {
			return "", false, incompleteTLS(limited)
		}

		handshake = append(handshake, input[offset+tlsRecordHeaderSize:recordEnd]...)
		offset = recordEnd

		if len(handshake) > 0 && handshake[0] != clientHelloType {
			return "", false, ErrNotTLS
		}

		if len(handshake) < 4 {
			continue
		}

		if helloSize == 0 {
			helloSize = 4 + readUint24(handshake[1:4])
			if helloSize > maxInputSize {
				return "", false, ErrNotTLS
			}
		}

		if len(handshake) < helloSize {
			continue
		}

		return parseClientHello(handshake[4:helloSize])
	}
}

func incompleteTLS(limited bool) error {
	if limited {
		return ErrNotTLS
	}

	return ErrIncomplete
}

func readUint24(b []byte) int {
	return int(b[0])<<16 | int(b[1])<<8 | int(b[2])
}

func parseClientHello(body []byte) (name string, ech bool, err error) {
	parser := byteParser{b: body, offset: 0}
	if !parser.skip(2 + 32) {
		return "", false, ErrNotTLS
	}

	sessionID, ok := parser.vector8()
	if !ok || len(sessionID) > 32 {
		return "", false, ErrNotTLS
	}

	cipherSuites, ok := parser.vector16()
	if !ok || len(cipherSuites) == 0 || len(cipherSuites)%2 != 0 {
		return "", false, ErrNotTLS
	}

	compression, ok := parser.vector8()
	if !ok || len(compression) == 0 {
		return "", false, ErrNotTLS
	}

	if parser.remaining() == 0 {
		return "", false, nil
	}

	extensions, ok := parser.vector16()
	if !ok || parser.remaining() != 0 {
		return "", false, ErrNotTLS
	}

	var serverName string

	sawServerName := false
	sawECH := false

	extensionParser := byteParser{b: extensions, offset: 0}
	for extensionParser.remaining() != 0 {
		extensionType, ok := extensionParser.uint16()
		if !ok {
			return "", false, ErrNotTLS
		}

		extensionData, ok := extensionParser.vector16()
		if !ok {
			return "", false, ErrNotTLS
		}

		switch extensionType {
		case extensionServerName:
			if sawServerName {
				return "", false, ErrNotTLS
			}

			serverName, ok = parseServerName(extensionData)
			if !ok {
				return "", false, ErrNotTLS
			}

			sawServerName = true
		case extensionECH:
			if sawECH {
				return "", false, ErrNotTLS
			}

			sawECH = true
		}
	}

	return serverName, sawECH, nil
}

func parseServerName(data []byte) (string, bool) {
	parser := byteParser{b: data, offset: 0}

	names, ok := parser.vector16()
	if !ok || len(names) == 0 || parser.remaining() != 0 {
		return "", false
	}

	var serverName string

	found := false

	nameParser := byteParser{b: names, offset: 0}
	for nameParser.remaining() != 0 {
		nameType, ok := nameParser.uint8()
		if !ok {
			return "", false
		}

		value, ok := nameParser.vector16()
		if !ok {
			return "", false
		}

		if nameType != 0 {
			continue
		}

		if found || len(value) == 0 {
			return "", false
		}

		serverName = string(value)
		found = true
	}

	return serverName, true
}

type byteParser struct {
	b      []byte
	offset int
}

func (p *byteParser) remaining() int {
	return len(p.b) - p.offset
}

func (p *byteParser) skip(n int) bool {
	if n < 0 || n > p.remaining() {
		return false
	}

	p.offset += n

	return true
}

func (p *byteParser) take(n int) ([]byte, bool) {
	if !p.skip(n) {
		return nil, false
	}

	return p.b[p.offset-n : p.offset], true
}

func (p *byteParser) uint8() (uint8, bool) {
	b, ok := p.take(1)
	if !ok {
		return 0, false
	}

	return b[0], true
}

func (p *byteParser) uint16() (uint16, bool) {
	b, ok := p.take(2)
	if !ok {
		return 0, false
	}

	return binary.BigEndian.Uint16(b), true
}

func (p *byteParser) vector8() ([]byte, bool) {
	size, ok := p.uint8()
	if !ok {
		return nil, false
	}

	return p.take(int(size))
}

func (p *byteParser) vector16() ([]byte, bool) {
	size, ok := p.uint16()
	if !ok {
		return nil, false
	}

	return p.take(int(size))
}
