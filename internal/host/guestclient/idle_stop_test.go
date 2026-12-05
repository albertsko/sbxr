package guestclient

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestPrepareDeadlineAndAttemptScopedCleanup(t *testing.T) {
	t.Parallel()

	const wrongNonce = "wrong nonce"

	for _, scenario := range []string{"slow success", "late success", "lost reply", wrongNonce} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				id := guestapi.IdleIdentity{
					Version:       guestapi.ActivityVersion,
					BootID:        "boot",
					ObserverEpoch: 1,
					Sequence:      2,
				}
				token := NewControlToken()
				start := time.Now()

				var (
					sent    guestapi.IdleStopResponse
					aborted bool
				)

				rpc := func(
					ctx context.Context,
					method guestapi.Method,
					request guestapi.IdleStopResponse,
					auth [32]byte,
				) (guestapi.IdleStopResponse, error) {
					deadline, ok := ctx.Deadline()
					if !ok || auth != token || request.IdleIdentity != id || len(request.Fence) != 64 {
						t.Fatal("unauthenticated, unbounded or unscoped request")
					}

					switch string(method) {
					case guestapi.MethodPrepareIdleStop:
						sent = request

						if deadline.Sub(start) != 10*time.Second {
							t.Fatal("incorrect prepare budget")
						}

						switch scenario {
						case "late success":
							time.Sleep(guestapi.IdlePrepareTimeout)
						case "lost reply":
							<-ctx.Done()
							return guestapi.IdleStopResponse{}, ctx.Err()
						case wrongNonce:
							request.Fence = strings.Repeat("z", 64)
						default:
							time.Sleep(5 * time.Second)
						}
					case guestapi.MethodAbortIdleStop:
						if aborted || request != sent || ctx.Err() != nil || time.Until(deadline) != time.Second {
							t.Fatal("cleanup used wrong attempt, duplicate abort or expired context")
						}

						aborted = true

						<-ctx.Done()

						return guestapi.IdleStopResponse{}, ctx.Err()
					default:
						t.Fatal("unexpected RPC")
					}

					return request, nil
				}

				reply, received, err := prepareIdleFence(t.Context(), id, token, rpc)
				if scenario == "slow success" {
					if err != nil || aborted || reply != sent || received.Sub(start) != 5*time.Second {
						t.Fatalf("slow prepare rejected: %v", err)
					}

					return
				}

				if err == nil || !aborted || reply.Fence != "" || time.Since(received) != time.Second {
					t.Fatal("failed prepare leaked a capability or measured cleanup as prepare time")
				}

				if scenario != wrongNonce && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("incorrect deadline error: %v", err)
				}
			})
		})
	}
}
