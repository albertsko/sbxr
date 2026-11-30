package dockerproxy

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	testCommit    = "commit"
	testUncovered = "uncovered"
)

func TestPublicAdmissionProvenance(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ method, target string }{
		{http.MethodPost, "/unknown/create"},
		{http.MethodGet, "/unclassified"},
		{http.MethodGet, "/v1.50/%69nfo"},
		{http.MethodPatch, "/version"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			o := newObserver()
			if err := o.beginAdmission(dir); err != nil {
				t.Fatal(err)
			}

			o.feedState(true)

			start := o.snapshot()
			if start.Reason != "" {
				t.Fatalf("metadata read lost public admission coverage: %s", start.Reason)
			}

			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, nil)

			release, ok := o.beginRequest(classifyRequest(req))
			if !ok {
				t.Fatal("request rejected before commit")
			}

			o.feedState(false)
			o.feedState(true)

			if after := o.snapshot(); after.Reason != "public_admission_unclassified" || after.Sequence <= start.Sequence {
				t.Fatalf("lost admission not reflected in snapshot: %+v", after)
			}

			release()

			if after := o.snapshot(); after.Reason != "" || after.Counts.Connections != 0 {
				t.Fatalf("completed unknown request remained active: %+v", after)
			}

			restarted := newObserver()
			if err := restarted.beginAdmission(dir); err != nil {
				t.Fatal(err)
			}

			restarted.feedState(true)

			release, _ = restarted.beginRequest(requestUnknown)
			release()

			if restarted.snapshot().Reason != "public_history_unavailable" {
				t.Fatal("restart recovered unknown public admission history")
			}
		})
	}
}

func TestIdleFence(t *testing.T) {
	t.Parallel()

	for _, change := range []string{"expired", "arrival", "event", "abort", testCommit, testUncovered} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				o := newObserver()
				if change != testUncovered {
					if err := o.beginAdmission(dir); err != nil {
						t.Fatal(err)
					}
				}

				o.feedState(true)
				a := o.finishInventory(o.snapshot())

				r := guestapi.ProxyGateRequest{
					Method: guestapi.MethodPrepareIdleStop, Fence: strings.Repeat("a", 64), ObserverEpoch: a.ObserverEpoch, Sequence: a.Sequence,
				}
				if change == testUncovered {
					if o.transition(r, a) {
						t.Fatal("prepared without public admission coverage")
					}

					return
				}

				if !o.transition(r, a) {
					t.Fatal("failed to prepare")
				}

				switch change {
				case "expired":
					time.Sleep(3 * time.Second)
				case "arrival":
					client, peer := net.Pipe()
					o.connection(client, http.StateNew)
					o.connection(client, http.StateClosed)
					_ = client.Close()
					_ = peer.Close()
				case "event":
					o.event()
				case "abort":
					r.Method = guestapi.MethodAbortIdleStop
					if !o.transition(r, a) {
						t.Fatal("failed to abort")
					}
				}

				r.Method = guestapi.MethodCommitIdleStop
				if o.transition(r, a) != (change == testCommit) || o.transition(r, a) {
					t.Fatal("fence consumed after invalidation or consumed twice")
				}

				if change == testCommit && newObserver().beginAdmission(dir) == nil {
					t.Fatal("observer restart reopened committed generation")
				}
			})
		})
	}
}

func TestArrivalRacesIdleCommit(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	o.feedState(true)
	a := o.finishInventory(o.snapshot())
	r := guestapi.ProxyGateRequest{
		Method: guestapi.MethodPrepareIdleStop, Fence: strings.Repeat("b", 64), ObserverEpoch: a.ObserverEpoch, Sequence: a.Sequence,
	}

	if !o.transition(r, a) {
		t.Fatal("failed to prepare")
	}

	client, peer := net.Pipe()
	defer func() { _ = peer.Close() }()
	defer func() { _ = client.Close() }()

	arrived := make(chan struct{})
	go func() {
		defer close(arrived)

		o.connection(client, http.StateNew)
	}()

	r.Method = guestapi.MethodCommitIdleStop
	committed := o.transition(r, a)

	<-arrived

	if !committed {
		if o.snapshot().Counts.Connections != 1 {
			t.Fatal("lost admitted client")
		}

		return
	}

	if o.snapshot().Counts.Connections != 0 {
		t.Fatal("committed generation admitted a client")
	}

	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}

	var data [1]byte
	if _, err := peer.Read(data[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("committed generation did not close arrival: %v", err)
	}
}
