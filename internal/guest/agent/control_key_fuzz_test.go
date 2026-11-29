package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func FuzzControlBinding(f *testing.F) {
	f.Add([]byte(`{"boot_id":"boot","token":"` + strings.Repeat("a1", sha256.Size) + `"}`))
	f.Add([]byte(`{"boot_id":"","token":""}`))
	f.Add([]byte(`{"token":[]}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		var params guestapi.BindControlRequest
		if err := decodeParams(body, &params); err != nil {
			return
		}

		key, ok := controlDigest(params.Token)
		token, err := hex.DecodeString(params.Token)

		valid := err == nil && len(token) == sha256.Size
		if ok != valid || (ok && key != sha256.Sum256(token)) {
			t.Fatal("wire token validity or digest mismatch")
		}
	})
}
