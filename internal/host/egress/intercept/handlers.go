package intercept

import (
	"net/http"
	"sync"
)

// The HTTP servers can return while a downstream handler is still forwarding.
// Seal admission before waiting so a late handler cannot start upstream work.
type handlers struct {
	mu      sync.Mutex
	active  sync.WaitGroup
	stopped bool
}

func (h *handlers) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		if h.stopped {
			h.mu.Unlock()
			return
		}

		h.active.Add(1)

		h.mu.Unlock()
		defer h.active.Done()

		next.ServeHTTP(w, r)
	})
}

func (h *handlers) stop() {
	h.mu.Lock()
	h.stopped = true
	h.mu.Unlock()
	h.active.Wait()
}
