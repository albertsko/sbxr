package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// BlobTransfer gates only body bytes of the selected OCI layer, never manifests or uploads.
type BlobTransfer struct {
	digest  string
	begun   chan struct{}
	release chan struct{}
	aborted chan struct{}
	unblock sync.Once
	end     sync.Once
	active  atomic.Int64
	written atomic.Int64
	first   atomic.Bool
}

// HoldBlob installs a one-use prefix barrier. Keep it armed through idle shutdown to catch retries.
func (s *Server) HoldBlob(digest string) (*BlobTransfer, func(), error) {
	//nolint:exhaustruct_v5 // Synchronization primitives start at zero.
	gate := &BlobTransfer{
		digest:  digest,
		begun:   make(chan struct{}),
		release: make(chan struct{}),
		aborted: make(chan struct{}),
	}
	if !s.transfer.CompareAndSwap(nil, gate) {
		return nil, nil, errors.New("registry transfer gate already armed")
	}

	return gate, func() {
		gate.end.Do(func() { close(gate.aborted) })
		s.transfer.CompareAndSwap(gate, nil)
	}, nil
}

// Started signals that the real registry flushed the first blob bytes.
func (g *BlobTransfer) Started() <-chan struct{} { return g.begun }

// Release permits the rest of a successful transfer to run at full speed.
func (g *BlobTransfer) Release() { g.unblock.Do(func() { close(g.release) }) }

// Stats returns current HTTP handlers and aggregate body bytes actually written.
func (g *BlobTransfer) Stats() (active, written int64) { return g.active.Load(), g.written.Load() }

func (s *Server) gateBlob(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g := s.transfer.Load()
		if g == nil || req.Method != http.MethodGet || !strings.HasSuffix(req.URL.Path, "/blobs/"+g.digest) {
			next.ServeHTTP(w, req)
			return
		}

		g.active.Add(1)
		defer g.active.Add(-1)

		ctx, cancel := context.WithTimeout(req.Context(), 2*time.Minute)
		defer cancel()

		next.ServeHTTP(&transferWriter{ResponseWriter: w, gate: g, ctx: ctx}, req)
	})
}

type transferWriter struct {
	http.ResponseWriter
	gate *BlobTransfer
	ctx  context.Context
}

func (w *transferWriter) Write(p []byte) (int, error) {
	gate := w.gate
	n := 0
	// Only the first request can send a prefix. Range retries cannot assemble the layer.
	if len(p) != 0 && gate.first.CompareAndSwap(false, true) {
		var err error

		n, err = w.ResponseWriter.Write(p[:min(1024, len(p))])
		gate.written.Add(int64(n))

		if err != nil {
			return n, fmt.Errorf("write registry prefix: %w", err)
		}

		if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
			return n, fmt.Errorf("flush registry prefix: %w", err)
		}

		close(gate.begun)
	}

	select {
	case <-w.ctx.Done():
		return n, fmt.Errorf("interrupted registry transfer: %w", w.ctx.Err())
	case <-gate.aborted:
		return n, errors.New("registry transfer gate closed")
	case <-gate.release:
	}

	count, err := w.ResponseWriter.Write(p[n:])
	gate.written.Add(int64(count))

	if err != nil {
		return n + count, fmt.Errorf("write registry layer: %w", err)
	}

	return n + count, nil
}
