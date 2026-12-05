package testnet

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

type dnsReplyHold struct {
	name    string
	started chan time.Time
	sent    chan error
	release <-chan struct{}
}

// HoldDNSReply holds the first A reply for name until release or context cancellation.
func (network *Network) HoldDNSReply(ctx context.Context, name string) (<-chan time.Time, <-chan error, func()) {
	release := make(chan struct{})
	hold := &dnsReplyHold{
		name:    dns.Fqdn(name),
		started: make(chan time.Time, 1),
		sent:    make(chan error, 1),
		release: release,
	}
	network.dnsHold.Store(hold)

	unblock := sync.OnceFunc(func() {
		network.dnsHold.CompareAndSwap(hold, nil)
		close(release)
	})
	stop := context.AfterFunc(ctx, unblock)

	return hold.started, hold.sent, func() {
		stop()
		unblock()
	}
}

func (network *Network) delayDNSReply(next dns.Handler) dns.Handler {
	return dns.HandlerFunc(func(writer dns.ResponseWriter, request *dns.Msg) {
		hold := network.dnsHold.Load()
		if hold != nil && len(request.Question) == 1 && request.Question[0].Qtype == dns.TypeA &&
			strings.EqualFold(request.Question[0].Name, hold.name) && network.dnsHold.CompareAndSwap(hold, nil) {
			hold.started <- time.Now()

			<-hold.release
			writer = heldDNSWriter{ResponseWriter: writer, sent: hold.sent}
		}

		next.ServeDNS(writer, request)
	})
}

type heldDNSWriter struct {
	dns.ResponseWriter
	sent chan<- error
}

func (w heldDNSWriter) WriteMsg(reply *dns.Msg) error {
	err := w.ResponseWriter.WriteMsg(reply)
	if err != nil {
		err = fmt.Errorf("send delayed authoritative DNS reply: %w", err)
	}

	w.sent <- err

	return err
}
