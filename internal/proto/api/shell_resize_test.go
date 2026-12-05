package api

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestShellResizeWireBounds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		wire  string
		valid bool
	}{
		{`{"capability":"s","rows":1,"columns":65535}`, true},
		{`{"capability":"s","rows":65535,"columns":1}`, true},
		{`{"capability":"s","rows":65536,"columns":1}`, false},
		{`{"capability":"s","rows":1,"columns":-1}`, false},
		{`{"capability":"s","rows":1}`, false},
		{`{"capability":"s","rows":0,"columns":1}`, false},
		{`{"rows":1,"columns":1}`, false},
	} {
		var request HostShellResizeRequest

		err := json.Unmarshal([]byte(tc.wire), &request, json.RejectUnknownMembers(true))
		if valid := err == nil && request.Validate() == nil; valid != tc.valid {
			t.Errorf("valid(%s) = %t, want %t", tc.wire, valid, tc.valid)
		}
	}
}

func FuzzHostShellResize(f *testing.F) {
	for _, seed := range []string{
		`{"capability":"opaque","rows":1,"columns":65535}`,
		`{"capability":"","rows":24,"columns":80}`,
		`{"capability":"opaque","rows":0,"columns":80}`,
		`{"capability":"opaque","rows":24,"columns":65536}`,
		`{"capability":"` + strings.Repeat("a", 129) + `","rows":1,"columns":1}`,
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, raw string) {
		var request HostShellResizeRequest
		if err := json.Unmarshal([]byte(raw), &request, json.RejectUnknownMembers(true)); err != nil {
			return
		}

		valid := request.Rows > 0 && request.Columns > 0 && len(request.Capability) >= 1 &&
			len(request.Capability) <= 128
		if (request.Validate() == nil) != valid {
			t.Fatalf(
				"unexpected validation result for capability length %d, size %dx%d",
				len(request.Capability),
				request.Rows,
				request.Columns,
			)
		}
	})
}
