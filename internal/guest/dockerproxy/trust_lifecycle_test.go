package dockerproxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
)

func TestTrustMutationCancellationPrecedesEngineAccess(t *testing.T) {
	t.Parallel()

	// Canceled operations must stop before reading Docker, obtaining image roots, or changing trust state.
	proxy := &Proxy{trust: new(trust.Manager), maxCreateBody: defaultMaxCreateBody}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	create := httptest.NewRecorder()
	proxy.serveCreate(
		create,
		httptest.NewRequestWithContext(
			ctx,
			http.MethodPost,
			containerCreatePath,
			strings.NewReader(`{"Image":"local"}`),
		),
		"",
	)

	remove := httptest.NewRecorder()
	proxy.serveDelete(remove, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/containers/id", nil), "", "id")

	if create.Code != http.StatusServiceUnavailable || remove.Code != http.StatusServiceUnavailable {
		t.Fatalf("create or delete entered canceled lifecycle: create=%d delete=%d", create.Code, remove.Code)
	}

	if err := proxy.handleContainerEvent(
		ctx,
		dockerEvent{Type: "container", Action: "destroy", ID: "id"},
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("destroy entered canceled lifecycle: %v", err)
	}

	if err := proxy.reconcilePorts(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("reconcile entered canceled lifecycle: %v", err)
	}
}
