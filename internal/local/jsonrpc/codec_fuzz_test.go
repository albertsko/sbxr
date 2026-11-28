package jsonrpc_test

import (
	"bytes"
	"encoding/json/jsontext"
	"testing"

	"github.com/albertsko/sbxr/internal/local/jsonrpc"
)

func FuzzDecode(f *testing.F) {
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"Host.List","params":{}}` + "\n"))
	f.Add([]byte(`{"jsonrpc":"2.0","id":2,"method":"Host.Status","params":{"name":"dev"}}` + "\n"))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"invalid","data":{"code":"usage"}}}` + "\n"))
	f.Add([]byte{})
	f.Add([]byte("{\n"))

	f.Fuzz(func(t *testing.T, wire []byte) {
		checkRequestRoundTrip(t, wire)

		for _, id := range []jsonrpc.ID{0, 1, 2, ^jsonrpc.ID(0)} {
			var result jsontext.Value

			// Invalid and mismatched responses are expected fuzz outcomes.
			_ = jsonrpc.NewReader(bytes.NewReader(wire)).ReadResponse(id, &result)
		}
	})
}

func checkRequestRoundTrip(t *testing.T, wire []byte) {
	t.Helper()

	request, err := jsonrpc.NewReader(bytes.NewReader(wire)).ReadRequest()
	if err != nil {
		return
	}

	var encoded bytes.Buffer
	if err := jsonrpc.NewWriter(&encoded).WriteRequest(request.ID, request.Method, request.Params); err != nil {
		t.Fatal(err)
	}

	decoded, err := jsonrpc.NewReader(&encoded).ReadRequest()
	if err != nil {
		t.Fatal(err)
	}

	paramsMatch := bytes.Equal(decoded.Params, request.Params)
	if len(request.Params) == 0 {
		paramsMatch = bytes.Equal(decoded.Params, []byte("null"))
	}

	if decoded.ID != request.ID || decoded.Method != request.Method || !paramsMatch {
		t.Errorf("second decode = %#v, want %#v", decoded, request)
	}
}
