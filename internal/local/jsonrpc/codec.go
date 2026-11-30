package jsonrpc

import (
	"bufio"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/albertsko/sbxr/internal/proto/api"
)

var (
	// ErrLineTooLong means a JSON-RPC object exceeded [MaxLineSize].
	ErrLineTooLong = errors.New("JSON-RPC line is too long")

	// ErrMissingNewline means a JSON-RPC object was not newline-terminated.
	ErrMissingNewline = errors.New("JSON-RPC object is missing its newline")

	// ErrInvalidEnvelope means a message is not a valid sbxr JSON-RPC envelope.
	ErrInvalidEnvelope = errors.New("invalid JSON-RPC envelope")

	// ErrIDMismatch means a response ID did not match its request ID.
	ErrIDMismatch = errors.New("JSON-RPC response ID mismatch")
)

// Reader decodes bounded newline-delimited JSON-RPC objects.
type Reader struct {
	reader *bufio.Reader
}

// NewReader returns a JSON-RPC reader for r.
func NewReader(r io.Reader) *Reader {
	return &Reader{
		reader: bufio.NewReaderSize(r, MaxLineSize+1),
	}
}

// ReadRequest reads and validates one request envelope.
func (r *Reader) ReadRequest() (Request, error) {
	line, err := r.readLine()
	if err != nil {
		return Request{}, err
	}

	var request Request
	if err := unmarshal(line, &request); err != nil {
		return Request{}, fmt.Errorf("decode JSON-RPC request: %w", err)
	}

	if request.JSONRPC != Version {
		return Request{}, fmt.Errorf("%w: version %q", ErrInvalidEnvelope, request.JSONRPC)
	}

	if request.Method == "" {
		return Request{}, fmt.Errorf("%w: request method is empty", ErrInvalidEnvelope)
	}

	return request, nil
}

// ReadResponse reads one response, matches its ID, and decodes a successful result.
func (r *Reader) ReadResponse(expectedID ID, result any) error {
	return r.readResponse(expectedID, result)
}

// ReadSwitchResponse reads a successful response before a protocol switch.
//
// After this method succeeds, the caller owns the raw connection. The caller
// must consume the returned bytes before reading directly from that connection,
// because the buffered JSON-RPC reader may already have read part of the raw
// stream. This is the switch used by api.MethodHostShell.
func (r *Reader) ReadSwitchResponse(expectedID ID, result any) ([]byte, error) {
	if err := r.readResponse(expectedID, result); err != nil {
		return nil, err
	}

	buffered, err := r.bufferedBytes()
	if err != nil {
		return nil, err
	}

	return buffered, nil
}

func (r *Reader) readResponse(expectedID ID, result any) error {
	line, err := r.readLine()
	if err != nil {
		return err
	}

	var response Response
	if err := unmarshal(line, &response); err != nil {
		return fmt.Errorf("decode JSON-RPC response: %w", err)
	}

	if response.JSONRPC != Version {
		return fmt.Errorf("%w: version %q", ErrInvalidEnvelope, response.JSONRPC)
	}

	if response.ID != expectedID {
		return fmt.Errorf("%w: got %d, want %d", ErrIDMismatch, response.ID, expectedID)
	}

	hasResult := len(response.Result) != 0
	hasError := response.Error != nil

	if hasResult == hasError {
		return fmt.Errorf("%w: response must contain exactly one of result or error", ErrInvalidEnvelope)
	}

	if response.Error != nil {
		return response.Error
	}

	if result == nil {
		return nil
	}

	if err := unmarshal(response.Result, result); err != nil {
		return fmt.Errorf("decode JSON-RPC result: %w", err)
	}

	return nil
}

func (r *Reader) readLine() ([]byte, error) {
	line, err := r.reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, ErrLineTooLong
	}

	if err != nil {
		if errors.Is(err, io.EOF) && len(line) != 0 {
			return nil, ErrMissingNewline
		}

		return nil, fmt.Errorf("read JSON-RPC line: %w", err)
	}

	line = line[:len(line)-1]
	if len(line) > MaxLineSize {
		return nil, ErrLineTooLong
	}

	if len(line) == 0 {
		return nil, fmt.Errorf("%w: empty line", ErrInvalidEnvelope)
	}

	return line, nil
}

func (r *Reader) bufferedBytes() ([]byte, error) {
	size := r.reader.Buffered()
	if size == 0 {
		return []byte{}, nil
	}

	buffered, err := r.reader.Peek(size)
	if err != nil {
		return nil, fmt.Errorf("peek buffered raw stream: %w", err)
	}

	result := append([]byte(nil), buffered...)

	if _, err := r.reader.Discard(size); err != nil {
		return nil, fmt.Errorf("discard buffered raw stream: %w", err)
	}

	return result, nil
}

// Writer encodes bounded newline-delimited JSON-RPC objects.
type Writer struct {
	writer io.Writer
}

// NewWriter returns a JSON-RPC writer for w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{writer: w}
}

// WriteRequest writes one request.
func (w *Writer) WriteRequest(id ID, method api.Method, params any) error {
	rawParams, err := marshal(params)
	if err != nil {
		return fmt.Errorf("encode JSON-RPC params for %s: %w", method, err)
	}

	request := Request{
		JSONRPC: Version,
		ID:      id,
		Method:  method,
		Params:  rawParams,
	}
	if err := w.writeLine(request); err != nil {
		return fmt.Errorf("write JSON-RPC request: %w", err)
	}

	return nil
}

// WriteResult writes one successful response.
func (w *Writer) WriteResult(id ID, result any) error {
	rawResult, err := marshal(result)
	if err != nil {
		return fmt.Errorf("encode JSON-RPC result: %w", err)
	}

	response := Response{
		JSONRPC: Version,
		ID:      id,
		Result:  rawResult,
		Error:   nil,
	}
	if err := w.writeLine(response); err != nil {
		return fmt.Errorf("write JSON-RPC result: %w", err)
	}

	return nil
}

// WriteError writes one error response.
func (w *Writer) WriteError(id ID, rpcError *Error) error {
	if rpcError == nil {
		return fmt.Errorf("%w: nil error response", ErrInvalidEnvelope)
	}

	response := Response{
		JSONRPC: Version,
		ID:      id,
		Result:  nil,
		Error:   rpcError,
	}
	if err := w.writeLine(response); err != nil {
		return fmt.Errorf("write JSON-RPC error: %w", err)
	}

	return nil
}

func (w *Writer) writeLine(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal JSON-RPC object: %w", err)
	}

	if len(payload) > MaxLineSize {
		return fmt.Errorf("%w: %d bytes exceeds %d", ErrLineTooLong, len(payload), MaxLineSize)
	}

	payload = append(payload, '\n')
	if err := writeAll(w.writer, payload); err != nil {
		return fmt.Errorf("write JSON-RPC line: %w", err)
	}

	return nil
}

func marshal(value any) ([]byte, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON value: %w", err)
	}

	return payload, nil
}

func unmarshal(payload []byte, value any) error {
	if err := json.Unmarshal(payload, value, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("unmarshal JSON value: %w", err)
	}

	return nil
}

func writeAll(w io.Writer, payload []byte) error {
	for len(payload) > 0 {
		written, err := w.Write(payload)
		if err != nil {
			return fmt.Errorf("write bytes: %w", err)
		}

		if written <= 0 || written > len(payload) {
			return io.ErrShortWrite
		}

		payload = payload[written:]
	}

	return nil
}
