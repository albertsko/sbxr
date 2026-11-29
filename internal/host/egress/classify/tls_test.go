package classify

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

const (
	testServerName = "server.example"
	testOuterName  = "outer.example"
)

func TestClientHelloSNIFromGoTLS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		config  func(testing.TB) *tls.Config
		wantSNI string
		wantECH bool
	}{
		{
			name: "ordinary client hello",
			config: func(tb testing.TB) *tls.Config {
				tb.Helper()

				return &tls.Config{ServerName: testServerName, MinVersion: tls.VersionTLS12}
			},
			wantSNI: testServerName,
		},
		{
			name: "encrypted client hello",
			config: func(tb testing.TB) *tls.Config {
				tb.Helper()

				return &tls.Config{
					ServerName:                     "inner.example",
					MinVersion:                     tls.VersionTLS13,
					EncryptedClientHelloConfigList: makeECHConfigList(tb, testOuterName),
				}
			},
			wantSNI: testOuterName,
			wantECH: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientHello := captureClientHello(t, tt.config(t))

			gotSNI, gotECH, err := ClientHelloSNI(clientHello)
			if err != nil {
				t.Fatal(err)
			}

			if gotSNI != tt.wantSNI || gotECH != tt.wantECH {
				t.Errorf("ClientHelloSNI() = (%q, %t), want (%q, %t)", gotSNI, gotECH, tt.wantSNI, tt.wantECH)
			}
		})
	}
}

func TestClientHelloSNIFragmentedRecords(t *testing.T) {
	t.Parallel()

	clientHello := captureClientHello(t, &tls.Config{
		ServerName: testServerName,
		MinVersion: tls.VersionTLS12,
	})
	fragmented := fragmentHandshakeRecord(t, clientHello, []int{1, 2, 7, 13})

	name, ech, err := ClientHelloSNI(fragmented)
	if err != nil {
		t.Fatal(err)
	}

	if name != testServerName || ech {
		t.Errorf("ClientHelloSNI() = (%q, %t), want (%q, false)", name, ech, testServerName)
	}
}

func TestClientHelloSNIErrors(t *testing.T) {
	t.Parallel()

	clientHello := captureClientHello(t, &tls.Config{
		ServerName: testServerName,
		MinVersion: tls.VersionTLS12,
	})
	wrongHandshake := slices.Clone(clientHello)
	wrongHandshake[tlsRecordHeaderSize] = 2

	tests := []struct {
		name  string
		input []byte
		want  error
	}{
		{name: "empty", input: nil, want: ErrIncomplete},
		{name: "partial header", input: clientHello[:4], want: ErrIncomplete},
		{name: "partial record", input: clientHello[:len(clientHello)-1], want: ErrIncomplete},
		{name: "not TLS", input: []byte("GET / HTTP/1.1\r\n\r\n"), want: ErrNotTLS},
		{name: "not ClientHello", input: wrongHandshake, want: ErrNotTLS},
		{name: "bounded input", input: makeZeroLengthRecords(maxInputSize + tlsRecordHeaderSize), want: ErrNotTLS},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := ClientHelloSNI(tt.input)
			if !errors.Is(err, tt.want) {
				t.Errorf("ClientHelloSNI() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func FuzzClientHelloSNI(f *testing.F) {
	plain := captureClientHello(f, &tls.Config{
		ServerName: testServerName,
		MinVersion: tls.VersionTLS12,
	})
	ech := captureClientHello(f, &tls.Config{
		ServerName:                     "inner.example",
		MinVersion:                     tls.VersionTLS13,
		EncryptedClientHelloConfigList: makeECHConfigList(f, testOuterName),
	})
	fragmented := fragmentHandshakeRecord(f, plain, []int{1, 2, 7})

	f.Add(plain)
	f.Add(ech)
	f.Add(fragmented)
	f.Add(plain[:4])
	f.Add([]byte("GET / HTTP/1.1\r\nHost: example.com\r\n\r\n"))

	f.Fuzz(func(t *testing.T, input []byte) {
		name, echPresent, err := ClientHelloSNI(input)
		if err != nil {
			if !errors.Is(err, ErrIncomplete) && !errors.Is(err, ErrNotTLS) {
				t.Fatalf("ClientHelloSNI() returned unexpected error: %v", err)
			}

			return
		}

		if len(name) > maxInputSize {
			t.Fatalf("ClientHelloSNI() returned %d-byte name", len(name))
		}

		againName, againECH, againErr := ClientHelloSNI(input)
		if againErr != nil || againName != name || againECH != echPresent {
			t.Fatalf(
				"ClientHelloSNI() is not deterministic: first (%q, %t, %v), second (%q, %t, %v)",
				name,
				echPresent,
				err,
				againName,
				againECH,
				againErr,
			)
		}
	})
}

func captureClientHello(tb testing.TB, config *tls.Config) []byte {
	tb.Helper()

	clientConn, serverConn := net.Pipe()

	tb.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	deadline := time.Now().Add(5 * time.Second)
	if err := clientConn.SetDeadline(deadline); err != nil {
		tb.Fatal(err)
	}

	if err := serverConn.SetDeadline(deadline); err != nil {
		tb.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- tls.Client(clientConn, config).HandshakeContext(tb.Context())
	}()

	header := make([]byte, tlsRecordHeaderSize)
	if _, err := io.ReadFull(serverConn, header); err != nil {
		tb.Fatalf("read ClientHello record header: %v", err)
	}

	recordSize := int(binary.BigEndian.Uint16(header[3:5]))
	if recordSize > maxInputSize-tlsRecordHeaderSize {
		tb.Fatalf("ClientHello record is too large: %d", recordSize)
	}

	record := make([]byte, tlsRecordHeaderSize+recordSize)
	copy(record, header)

	if _, err := io.ReadFull(serverConn, record[tlsRecordHeaderSize:]); err != nil {
		tb.Fatalf("read ClientHello record payload: %v", err)
	}

	_ = serverConn.Close()

	if err := <-errCh; err == nil {
		tb.Fatal("TLS handshake unexpectedly succeeded without a server")
	}

	return record
}

func makeECHConfigList(tb testing.TB, publicName string) []byte {
	tb.Helper()

	privateKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}

	publicKey := privateKey.PublicKey().Bytes()

	contents := []byte{1}
	contents = binary.BigEndian.AppendUint16(contents, 0x0020)
	contents = binary.BigEndian.AppendUint16(contents, uint16(len(publicKey)))
	contents = append(contents, publicKey...)
	contents = binary.BigEndian.AppendUint16(contents, 4)
	contents = binary.BigEndian.AppendUint16(contents, 1)
	contents = binary.BigEndian.AppendUint16(contents, 1)
	contents = append(contents, 0xff, byte(len(publicName)))
	contents = append(contents, publicName...)
	contents = binary.BigEndian.AppendUint16(contents, 0)

	config := binary.BigEndian.AppendUint16(nil, extensionECH)
	config = binary.BigEndian.AppendUint16(config, uint16(len(contents)))
	config = append(config, contents...)

	list := binary.BigEndian.AppendUint16(nil, uint16(len(config)))

	return append(list, config...)
}

func fragmentHandshakeRecord(tb testing.TB, record []byte, sizes []int) []byte {
	tb.Helper()

	if len(record) < tlsRecordHeaderSize {
		tb.Fatal("TLS record is shorter than its header")
	}

	recordSize := int(binary.BigEndian.Uint16(record[3:5]))
	if len(record) != tlsRecordHeaderSize+recordSize {
		tb.Fatal("TLS record length is inconsistent")
	}

	payload := record[tlsRecordHeaderSize:]
	fragmented := make([]byte, 0, len(record)+len(sizes)*tlsRecordHeaderSize)

	offset := 0
	for _, size := range sizes {
		if size <= 0 || size > len(payload)-offset {
			tb.Fatalf("invalid TLS fragment size %d", size)
		}

		fragmented = appendTLSRecord(fragmented, record[1:3], payload[offset:offset+size])
		offset += size
	}

	if offset < len(payload) {
		fragmented = appendTLSRecord(fragmented, record[1:3], payload[offset:])
	}

	return fragmented
}

func appendTLSRecord(dst, version, payload []byte) []byte {
	dst = append(dst, tlsHandshakeRecord)
	dst = append(dst, version...)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(payload)))

	return append(dst, payload...)
}

func makeZeroLengthRecords(size int) []byte {
	records := make([]byte, 0, size)
	for len(records) < size {
		records = appendTLSRecord(records, []byte{3, 3}, nil)
	}

	return records
}
