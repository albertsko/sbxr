package resolver

import (
	"testing"

	"github.com/ebitengine/purego"
	"github.com/miekg/dns"
)

func TestNativeTTL(t *testing.T) {
	t.Parallel()

	var callback func(uintptr, uint32, uint32, int32, string, uint16, uint16, uint16, *byte, uint32, *nativeResult)
	purego.RegisterFunc(&callback, recordCallback)

	for _, ttl := range []uint32{0, 37} {
		result := new(nativeResult)
		result.reply = new(dns.Msg)
		address := [4]byte{192, 0, 2, 1}
		callback(0, 2, 0, 0, "test.local.", dns.TypeA, dns.ClassINET, 4, &address[0], ttl, result)
		address[3] = 2

		if !result.done || result.err != nil || len(result.reply.Answer) != 1 {
			t.Fatalf("native callback: %+v", result)
		}

		rr := result.reply.Answer[0].(*dns.A)
		if rr.Hdr.Ttl != ttl || rr.A.String() != "192.0.2.1" {
			t.Fatalf("native answer: %v", rr)
		}
	}
}
