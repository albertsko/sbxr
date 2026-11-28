package jsonrpc

import (
	"encoding/json/jsontext"
	"fmt"

	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	// Version is the JSON-RPC protocol version written on every message.
	Version = "2.0"

	// MaxLineSize is the maximum JSON object size, excluding its newline.
	MaxLineSize = 1 << 20
)

// ID correlates one request and response.
type ID uint64

// Request is one decoded JSON-RPC request.
type Request struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      ID             `json:"id"`
	Method  api.Method     `json:"method"`
	Params  jsontext.Value `json:"params"`
}

// DecodeParams decodes request parameters and rejects unknown object members.
func (r Request) DecodeParams(params any) error {
	if err := unmarshal(r.Params, params); err != nil {
		return fmt.Errorf("decode JSON-RPC params for %s: %w", r.Method, err)
	}

	return nil
}

// Response is one decoded JSON-RPC response.
type Response struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      ID             `json:"id"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
}

// Error is a JSON-RPC error object.
type Error struct {
	Code    ErrorNumber `json:"code"`
	Message string      `json:"message"`
	Data    ErrorData   `json:"data"`
}

// Error returns the human-readable JSON-RPC error message.
func (e *Error) Error() string {
	return e.Message
}

// ErrorData contains sbxr's stable machine-readable error code.
type ErrorData struct {
	Code api.ErrorCode `json:"code"`
}

// ErrorNumber is a JSON-RPC protocol error number.
type ErrorNumber int

const (
	ErrorParse          ErrorNumber = -32700
	ErrorInvalidRequest ErrorNumber = -32600
	ErrorMethodNotFound ErrorNumber = -32601
	ErrorInvalidParams  ErrorNumber = -32602
	ErrorInternal       ErrorNumber = -32603
)
