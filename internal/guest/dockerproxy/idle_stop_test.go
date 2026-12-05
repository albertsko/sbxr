package dockerproxy

import (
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

func provePreparation(o *activityObserver, r guestapi.ProxyGateRequest) bool {
	if !o.reserve(r.Fence) {
		return false
	}

	r.Method = guestapi.ProxyInspectPrepare

	a := o.finishInventory(o.snapshot())
	if !o.recordProof(r, a) {
		return false
	}

	r.Method = guestapi.MethodPrepareIdleStop

	return o.transition(r, a)
}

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

			if after := o.snapshot(); after.Reason != "public_admission_unclassified" ||
				after.Sequence <= start.Sequence {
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
					Method:        guestapi.MethodPrepareIdleStop,
					Fence:         strings.Repeat("a", 64),
					ObserverEpoch: a.ObserverEpoch,
					Sequence:      a.Sequence,
				}
				if change == testUncovered {
					if o.transition(r, a) {
						t.Fatal("prepared without public admission coverage")
					}

					return
				}

				if !o.reserve(r.Fence) {
					t.Fatal("failed to reserve")
				}

				time.Sleep(8 * time.Second)

				r.Method = guestapi.ProxyInspectPrepare
				if !o.recordProof(r, a) {
					t.Fatal("prepare inventory rejected")
				}

				r.Method = guestapi.MethodPrepareIdleStop
				if !o.transition(r, a) {
					t.Fatal("failed to prepare")
				}

				switch change {
				case "expired":
					time.Sleep(3 * time.Second)
				case "arrival":
					release, _ := o.beginRequest(requestBound)
					release()
				case "event":
					o.event()
				case "abort":
					r.Method = guestapi.MethodAbortIdleStop
					if !o.transition(r, a) {
						t.Fatal("failed to abort")
					}
				}

				r.Method = guestapi.MethodAbortIdleStop
				wrong := r

				wrong.Fence = strings.Repeat("c", 64)
				if o.transition(wrong, a) {
					t.Fatal("wrong nonce released fence")
				}

				r.Method = guestapi.ProxyInspectCommit
				_ = o.recordProof(r, o.finishInventory(o.snapshot()))

				r.Method = guestapi.MethodCommitIdleStop
				if o.transition(r, a) != (change == testCommit) || o.transition(r, a) {
					t.Fatal("fence consumed after invalidation or consumed twice")
				}

				if change == testCommit && newObserver().beginAdmission(dir) == nil {
					t.Fatal("observer restart reopened committed generation")
				}

				if change == testCommit {
					r.Method = guestapi.MethodAbortIdleStop
					if o.transition(r, a) {
						t.Fatal("abort reopened committed gate")
					}
				}
			})
		})
	}
}

func TestProvisionalReservationRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		o := newObserver()
		if err := o.beginAdmission(dir); err != nil {
			t.Fatal(err)
		}

		o.feedState(true)

		old, next := strings.Repeat("1", 64), strings.Repeat("2", 64)

		abort := guestapi.ProxyGateRequest{Method: guestapi.MethodAbortIdleStop, Fence: old}
		if !o.reserve(old) || o.reserve(next) {
			t.Fatal("exclusive provisional reservation missing")
		}

		time.Sleep(guestapi.IdlePrepareTimeout)

		if !o.reserve(next) || o.transition(abort, guestapi.GuestActivity{}) {
			t.Fatal("lost prepare did not expire or stale abort cleared replacement")
		}

		abort.Fence = next
		if !o.transition(abort, guestapi.GuestActivity{}) || !o.reserve(old) {
			t.Fatal("exact abort did not release provisional reservation")
		}

		release, ok := o.beginRequest(requestBound)
		if !ok {
			t.Fatal("arrival failed to invalidate provisional reservation")
		}

		release()

		if o.recordProof(
			guestapi.ProxyGateRequest{Method: guestapi.ProxyInspectPrepare, Fence: old},
			o.finishInventory(o.snapshot()),
		) {
			t.Fatal("invalidated inventory accepted")
		}
	})
}

func TestObservationBudgets(t *testing.T) {
	t.Parallel()

	if observationBudget("") != time.Second || observationBudget(guestapi.ProxyInspectPrepare) != 10*time.Second ||
		observationBudget(guestapi.ProxyInspectCommit) != 3*time.Second {
		t.Fatal("private IPC deadline truncated or extended")
	}
}

func TestRequestAdmissionRacesIdleCommit(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	o.feedState(true)
	a := o.finishInventory(o.snapshot())
	r := guestapi.ProxyGateRequest{
		Method:        guestapi.MethodPrepareIdleStop,
		Fence:         strings.Repeat("b", 64),
		ObserverEpoch: a.ObserverEpoch,
		Sequence:      a.Sequence,
	}

	if !o.reserve(r.Fence) {
		t.Fatal("failed to reserve")
	}

	r.Method = guestapi.ProxyInspectPrepare
	if !o.recordProof(r, a) {
		t.Fatal("failed to prove prepare")
	}

	r.Method = guestapi.MethodPrepareIdleStop
	if !o.transition(r, a) {
		t.Fatal("failed to prepare")
	}

	arrived := make(chan bool, 1)

	r.Method = guestapi.ProxyInspectCommit
	if !o.recordProof(r, o.finishInventory(o.snapshot())) {
		t.Fatal("failed to prove commit")
	}

	go func() {
		release, admitted := o.beginRequest(requestBound)
		if admitted {
			release()
		}

		arrived <- admitted
	}()

	r.Method = guestapi.MethodCommitIdleStop
	committed := o.transition(r, a)

	if admitted := <-arrived; committed == admitted {
		t.Fatalf("commit=%t, request admitted=%t; exactly one must succeed", committed, admitted)
	}
}
