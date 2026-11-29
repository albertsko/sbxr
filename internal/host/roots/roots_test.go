package roots

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

const mozillaSHA256 = "427c064216761a1e72a8b30f0d954d08cb6e4435a82091fb865afd20c8497285"

func TestPinnedMozillaBundle(t *testing.T) {
	t.Parallel()

	bundle := PEM()
	sum := sha256.Sum256(bundle)

	if got := hex.EncodeToString(sum[:]); got != mozillaSHA256 {
		t.Fatalf("Mozilla bundle SHA-256 = %s, want %s", got, mozillaSHA256)
	}

	if !bytes.Contains(bundle, []byte("BEGIN CERTIFICATE")) {
		t.Fatal("Mozilla bundle contains no certificates")
	}

	if _, err := Pool(); err != nil {
		t.Fatal(err)
	}

	clear(bundle)

	if fresh := PEM(); len(fresh) == 0 || fresh[0] == 0 {
		t.Fatal("mutating returned PEM changed embedded roots")
	}
}
