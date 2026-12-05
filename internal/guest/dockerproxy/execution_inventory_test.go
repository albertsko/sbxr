package dockerproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
)

func observationTestProxy(t *testing.T, responses map[string]string) *Proxy {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}

		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
	}
	t.Cleanup(transport.CloseIdleConnections)

	return &Proxy{activity: newObserver(), transport: transport, inventoryRoot: t.TempDir()}
}

func TestExecutionInventoryRejectsMissingEvidence(t *testing.T) {
	t.Parallel()

	containerID := strings.Repeat("a", 64)
	execID := strings.Repeat("b", 64)
	containers := `[{"Id":"` + containerID + `","State":"running"}]`
	inspect := `{"Id":"` + containerID + `","ExecIDs":["` + execID + `"]}`
	execution := `{"ID":"` + execID + `","ContainerID":"` + containerID + `"`

	for _, tc := range []struct {
		name, list, container, exec string
		wantLive, wantExec          uint32
		wantErr                     bool
	}{
		{name: "empty", list: `[]`},
		{name: "missing list", list: `null`, wantErr: true},
		{name: "missing exec list", list: containers, container: `{"Id":"` + containerID + `"}`, wantErr: true},
		{
			name: "empty exec list", list: containers,
			container: `{"Id":"` + containerID + `","ExecIDs":null}`, wantLive: 1,
		},
		{name: "unknown exec", list: containers, container: inspect, exec: execution + `}`, wantErr: true},
		{
			name: "created exec", list: containers, container: inspect,
			exec: execution + `,"Running":false}`, wantLive: 1,
		},
		{
			name: "running exec", list: containers, container: inspect,
			exec: execution + `,"Running":true}`, wantLive: 1, wantExec: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proxy := observationTestProxy(t, map[string]string{
				auxInfoPath:                            pinnedAuxInfo,
				auxPluginsPath:                         `[]`,
				containerListPath:                      tc.list,
				"/containers/" + containerID + "/json": tc.container,
				"/exec/" + execID + "/json":            tc.exec,
			})

			live, execs, err := proxy.executionInventory(t.Context())
			if (err != nil) != tc.wantErr || live != tc.wantLive || execs != tc.wantExec {
				t.Fatalf("executionInventory = (%d, %d, %v)", live, execs, err)
			}
		})
	}
}

func TestExecutionInventoryRequiresInactiveSwarm(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, info string }{
		{"manager", `{"Swarm":{"LocalNodeState":"active","ControlAvailable":true}}`},
		{"worker", `{"Swarm":{"LocalNodeState":"active","ControlAvailable":false}}`},
		{"joining", `{"Swarm":{"LocalNodeState":"pending","ControlAvailable":false}}`},
		{"locked", `{"Swarm":{"LocalNodeState":"locked","ControlAvailable":false}}`},
		{"inconsistent", `{"Swarm":{"LocalNodeState":"inactive","ControlAvailable":true}}`},
		{"unknown control", `{"Swarm":{"LocalNodeState":"inactive"}}`},
		{"swarm missing", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proxy := observationTestProxy(
				t,
				map[string]string{auxInfoPath: tc.info, auxPluginsPath: `[]`, containerListPath: `[]`},
			)
			if _, _, err := proxy.executionInventory(t.Context()); err == nil {
				t.Fatal("swarm scheduler allowed empty inventory")
			}
		})
	}
}

func TestExecutionInventoryBlocksDelayedContainerRestarts(t *testing.T) {
	t.Parallel()

	id := strings.Repeat("a", 64)

	const (
		exited    = "exited"
		onFailure = `"on-failure"`
	)

	for _, tc := range []struct {
		name, state, policy string
		restarting, wantErr bool
		wantLive            uint32
	}{
		{name: "disabled", state: exited, policy: `"no"`},
		{name: "empty disabled", state: "created", policy: `""`},
		{name: "never started", state: "created", policy: `"always"`},
		{name: "manually stopped", state: exited, policy: `"unless-stopped"`},
		{name: "retries exhausted", state: exited, policy: onFailure},
		{name: "state disagrees", state: exited, policy: onFailure, restarting: true, wantErr: true},
		{name: "in backoff", state: "restarting", policy: onFailure, restarting: true, wantLive: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			proxy := observationTestProxy(t, map[string]string{
				auxInfoPath:       pinnedAuxInfo,
				auxPluginsPath:    `[]`,
				containerListPath: fmt.Sprintf(`[{"Id":%q,"State":%q}]`, id, tc.state),
				"/containers/" + id + "/json": fmt.Sprintf(`{"Id":%q,"ExecIDs":null,
"State":{"Status":%q,"Running":%t,"Restarting":%t},"HostConfig":{"RestartPolicy":{"Name":%s}}}`,
					id, tc.state, tc.state == "restarting", tc.restarting, tc.policy),
			})

			live, _, err := proxy.executionInventory(t.Context())
			if (err != nil) != tc.wantErr || live != tc.wantLive {
				t.Fatalf("executionInventory = (%d, _, %v)", live, err)
			}
		})
	}
}

func TestTransientContainerEventsInvalidateQuietTime(t *testing.T) {
	t.Parallel()

	proxy := observationTestProxy(t, map[string]string{
		dockerEventsPath: `{"Type":"container","Action":"start","timeNano":1}
{"Type":"container","Action":"die","timeNano":2}`,
	})
	before := proxy.activity.snapshot()
	since := ""

	hadEvent, err := proxy.watchEventsOnce(t.Context(), &since)
	if !hadEvent || !errors.Is(err, io.EOF) || since != "1970-01-01T00:00:00.000000002Z" {
		t.Fatalf("watchEventsOnce = (%v, %v), since = %q", hadEvent, err, since)
	}

	after := proxy.activity.snapshot()
	if after.Sequence < before.Sequence+3 || before.ObserverEpoch == after.ObserverEpoch {
		t.Fatal("short workload and feed loss must invalidate quiet time")
	}
}

func TestEventFeedRequiresSubscriptionWitness(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		proxy := &Proxy{activity: o}
		reader, writer := io.Pipe()
		done := make(chan error, 1)

		go func() {
			since := ""

			_, err := proxy.readEvents(t.Context(), &since, reader)
			done <- err
		}()

		synctest.Wait()

		before := o.snapshot()
		if before.Reason != reasonEventFeedUnavailable || o.finishInventory(before).Complete {
			t.Fatal("headers alone authorized an inventory")
		}

		if _, err := io.WriteString(writer, "{\"Type\":\"container\",\"Action\":\"start\"}\n"); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()

		if o.finishInventory(before).Complete || !o.finishInventory(o.snapshot()).Complete {
			t.Fatal("only an inventory started after the witness can be complete")
		}

		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}

		if err := <-done; !errors.Is(err, io.EOF) || o.snapshot().Reason != reasonEventFeedUnavailable {
			t.Fatalf("feed loss did not invalidate subscription: %v, %+v", err, o.snapshot())
		}
	})
}

func TestBuildHistoryPreservesOtherCoverage(t *testing.T) {
	t.Parallel()

	o := newObserver()
	if err := o.beginAdmission(t.TempDir()); err != nil {
		t.Fatal(err)
	}

	o.event()

	for _, active := range []uint32{0, 2} {
		observation := o.snapshot()
		recordBuildHistory(&observation, active, nil)

		got := o.finishInventory(observation)
		if !got.Complete || got.Counts.Builds != active || got.Reason != "" {
			t.Fatalf("history count %d: %+v", active, got)
		}
	}

	observation := o.snapshot()
	observation.Reason = reasonEventFeedUnavailable
	recordBuildHistory(&observation, 2, nil)

	if got := o.finishInventory(
		observation,
	); got.Complete || got.Counts.Builds != 2 ||
		got.Reason != reasonEventFeedUnavailable {
		t.Fatalf("successful history erased missing coverage: %+v", got)
	}

	recordBuildHistory(&observation, 0, io.ErrUnexpectedEOF)

	if got := o.finishInventory(observation); got.Complete || got.Reason != "build_history_unavailable" {
		t.Fatalf("failed history appeared complete: %+v", got)
	}
}
