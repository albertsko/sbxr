package jsonrpc_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestRequestRoundTrip(t *testing.T) {
	t.Parallel()

	const hostName = "dev"

	var wire bytes.Buffer

	writer := jsonrpc.NewWriter(&wire)
	want := api.HostStatusRequest{Name: hostName}

	if err := writer.WriteRequest(42, api.MethodHostStatus, want); err != nil {
		t.Fatal(err)
	}

	request, err := jsonrpc.NewReader(&wire).ReadRequest()
	if err != nil {
		t.Fatal(err)
	}

	if request.ID != 42 {
		t.Errorf("request ID = %d, want 42", request.ID)
	}

	if request.Method != api.MethodHostStatus {
		t.Errorf("request method = %q, want %q", request.Method, api.MethodHostStatus)
	}

	var got api.HostStatusRequest
	if err := request.DecodeParams(&got); err != nil {
		t.Fatal(err)
	}

	if got != want {
		t.Errorf("request params = %#v, want %#v", got, want)
	}
}

func TestResponseRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		write func(*jsonrpc.Writer) error
		check func(*testing.T, error, api.HostUseResult)
	}{
		{
			name: "result",
			write: func(writer *jsonrpc.Writer) error {
				return writer.WriteResult(7, api.HostUseResult{Name: "dev"})
			},
			check: func(t *testing.T, err error, result api.HostUseResult) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}

				if result.Name != "dev" {
					t.Errorf("result name = %q, want dev", result.Name)
				}
			},
		},
		{
			name: "error",
			write: func(writer *jsonrpc.Writer) error {
				return writer.WriteError(7, &jsonrpc.Error{
					Code:    jsonrpc.ErrorInvalidParams,
					Message: "host name is invalid",
					Data: jsonrpc.ErrorData{
						Code: api.ErrorCodeUsage,
					},
				})
			},
			check: func(t *testing.T, err error, _ api.HostUseResult) {
				t.Helper()

				rpcError, ok := errors.AsType[*jsonrpc.Error](err)
				if !ok {
					t.Fatalf("error = %v, want *jsonrpc.Error", err)
				}

				if rpcError.Data.Code != api.ErrorCodeUsage {
					t.Errorf("error data code = %q, want %q", rpcError.Data.Code, api.ErrorCodeUsage)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var wire bytes.Buffer
			if err := tt.write(jsonrpc.NewWriter(&wire)); err != nil {
				t.Fatal(err)
			}

			var result api.HostUseResult

			err := jsonrpc.NewReader(&wire).ReadResponse(7, &result)
			tt.check(t, err, result)
		})
	}
}

func TestReaderRejectsInvalidMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		wire string
		read func(*jsonrpc.Reader) error
		is   error
	}{
		{
			name: "missing newline",
			wire: `{"jsonrpc":"2.0","id":1,"method":"Host.List","params":{}}`,
			read: readRequest,
			is:   jsonrpc.ErrMissingNewline,
		},
		{
			name: "empty line",
			wire: "\n",
			read: readRequest,
			is:   jsonrpc.ErrInvalidEnvelope,
		},
		{
			name: "wrong version",
			wire: `{"jsonrpc":"1.0","id":1,"method":"Host.List","params":{}}` + "\n",
			read: readRequest,
			is:   jsonrpc.ErrInvalidEnvelope,
		},
		{
			name: "empty method",
			wire: `{"jsonrpc":"2.0","id":1,"method":"","params":{}}` + "\n",
			read: readRequest,
			is:   jsonrpc.ErrInvalidEnvelope,
		},
		{
			name: "unknown member",
			wire: `{"jsonrpc":"2.0","id":1,"method":"Host.List","params":{},"extra":true}` + "\n",
			read: readRequest,
		},
		{
			name: "duplicate member",
			wire: `{"jsonrpc":"2.0","id":1,"id":2,"method":"Host.List","params":{}}` + "\n",
			read: readRequest,
		},
		{
			name: "ID mismatch",
			wire: `{"jsonrpc":"2.0","id":2,"result":{}}` + "\n",
			read: readResponse,
			is:   jsonrpc.ErrIDMismatch,
		},
		{
			name: "result and error",
			wire: `{"jsonrpc":"2.0","id":1,"result":{},` +
				`"error":{"code":-32603,"message":"failed","data":{"code":"conflict"}}}` + "\n",
			read: readResponse,
			is:   jsonrpc.ErrInvalidEnvelope,
		},
		{
			name: "missing result and error",
			wire: `{"jsonrpc":"2.0","id":1}` + "\n",
			read: readResponse,
			is:   jsonrpc.ErrInvalidEnvelope,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.read(jsonrpc.NewReader(strings.NewReader(tt.wire)))
			if err == nil {
				t.Fatal("read succeeded")
			}

			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("error = %v, want errors.Is(_, %v)", err, tt.is)
			}
		})
	}
}

func TestCodecEnforcesLineLimit(t *testing.T) {
	t.Parallel()

	t.Run("read", func(t *testing.T) {
		t.Parallel()

		wire := strings.Repeat(" ", jsonrpc.MaxLineSize+1) + "\n"

		_, err := jsonrpc.NewReader(strings.NewReader(wire)).ReadRequest()
		if !errors.Is(err, jsonrpc.ErrLineTooLong) {
			t.Errorf("error = %v, want errors.Is(_, ErrLineTooLong)", err)
		}
	})

	t.Run("write", func(t *testing.T) {
		t.Parallel()

		params := struct {
			Value string `json:"value"`
		}{
			Value: strings.Repeat("x", jsonrpc.MaxLineSize),
		}

		err := jsonrpc.NewWriter(&bytes.Buffer{}).WriteRequest(1, api.MethodHostList, params)
		if !errors.Is(err, jsonrpc.ErrLineTooLong) {
			t.Errorf("error = %v, want errors.Is(_, ErrLineTooLong)", err)
		}
	})
}

func TestReadSwitchResponseReturnsBufferedRawBytes(t *testing.T) {
	t.Parallel()

	const raw = "raw shell bytes"

	var response bytes.Buffer

	const capability = "opaque-session"
	if err := jsonrpc.NewWriter(&response).WriteResult(9, api.HostShellResult{Capability: capability}); err != nil {
		t.Fatal(err)
	}

	response.WriteString(raw)

	var result api.HostShellResult

	buffered, err := jsonrpc.NewReader(&response).ReadSwitchResponse(9, &result)
	if err != nil {
		t.Fatal(err)
	}

	if string(buffered) != raw {
		t.Errorf("buffered bytes = %q, want %q", buffered, raw)
	}

	if result.Capability != capability {
		t.Error("switch response did not return the shell capability")
	}
}

func readRequest(reader *jsonrpc.Reader) error {
	_, err := reader.ReadRequest()
	if err != nil {
		return fmt.Errorf("read request: %w", err)
	}

	return nil
}

func readResponse(reader *jsonrpc.Reader) error {
	if err := reader.ReadResponse(1, &struct{}{}); err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	return nil
}
