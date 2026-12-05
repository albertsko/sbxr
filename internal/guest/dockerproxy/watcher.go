package dockerproxy

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	dockerEventsPath    = "/events"
	eventReconnectStart = 100 * time.Millisecond
	eventReconnectMax   = 5 * time.Second
	maxEventSize        = 1 << 20
)

type dockerEvent struct {
	Type   string `json:"Type"`
	Scope  string `json:"scope"`
	Action string `json:"Action"`
	Status string `json:"status"`
	ID     string `json:"id"`
	Actor  struct {
		ID string `json:"ID"`
	} `json:"Actor"`
	Time     int64 `json:"time"`
	TimeNano int64 `json:"timeNano"`
}

func (proxy *Proxy) watchEventEpochs(ctx context.Context, guard *replayGuard) {
	since := "1"
	backoff := eventReconnectStart
	reconnecting := false

	for ctx.Err() == nil {
		if reconnecting {
			if err := proxy.reconcilePorts(ctx); err != nil {
				proxy.logger.DebugContext(
					ctx,
					"reconcile published ports after Docker event reconnect",
					logKeyError,
					err,
				)
			}
		}

		var (
			hadEvent bool
			err      error
		)

		if guard == nil {
			hadEvent, err = proxy.watchEventsOnce(ctx, &since)
		} else {
			hadEvent, err = proxy.watchReplayEpoch(ctx, guard)
		}

		reconnecting = true

		if ctx.Err() != nil {
			return
		}

		if err != nil {
			proxy.logger.DebugContext(ctx, "watch Docker destroy events", logKeyError, err)
		}

		if hadEvent {
			backoff = eventReconnectStart
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}

			return
		case <-timer.C:
		}

		backoff = min(backoff*2, eventReconnectMax)
	}
}

func (proxy *Proxy) reconcilePorts(ctx context.Context) error {
	var portsErr error

	snapshot := func(ctx context.Context) (map[string][]string, error) {
		containerIDs, mounts, err := proxy.containerMountInventory(ctx)
		if err != nil {
			return nil, err
		}

		reconcileCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
		defer cancel()

		if err := proxy.hostClient.Reconcile(
			reconcileCtx,
			guestapi.PortsReconcileRequest{ContainerIDs: containerIDs},
		); err != nil {
			portsErr = fmt.Errorf("reconcile published ports: %w", err)
		}

		return mounts, nil
	}

	if proxy.trust != nil {
		err := proxy.trust.Reconcile(ctx, snapshot)
		return errors.Join(portsErr, err)
	}

	_, err := snapshot(ctx)

	return errors.Join(portsErr, err)
}

func (proxy *Proxy) containerMountInventory(ctx context.Context) ([]string, map[string][]string, error) {
	response, err := proxy.internalGet(ctx, "/containers/json", url.Values{"all": {"1"}})
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return nil, nil, fmt.Errorf("read Docker container list: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, nil, dockerResponseError(response.StatusCode, body)
	}

	var containers []struct {
		ID     string `json:"Id"`
		Mounts []struct {
			Source string `json:"Source"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal(body, &containers); err != nil {
		return nil, nil, fmt.Errorf("decode Docker container list: %w", err)
	}

	containerIDs := make([]string, 0, len(containers))

	containerMounts := make(map[string][]string, len(containers))
	for _, container := range containers {
		if container.ID == "" {
			continue
		}

		containerIDs = append(containerIDs, container.ID)
		for _, mount := range container.Mounts {
			if mount.Source != "" {
				containerMounts[container.ID] = append(containerMounts[container.ID], mount.Source)
			}
		}
	}

	return containerIDs, containerMounts, nil
}

func (proxy *Proxy) watchEventsOnce(ctx context.Context, since *string) (bool, error) {
	return proxy.watchFrom(ctx, since, nil, nil)
}

func (proxy *Proxy) watchFrom(
	ctx context.Context,
	since *string,
	guard *replayGuard,
	onHeaders func() error,
) (bool, error) {
	filters, err := json.Marshal(map[string][]string{
		"type": {containerEventType},
	})
	if err != nil {
		return false, fmt.Errorf("marshal Docker event filters: %w", err)
	}

	query := url.Values{"filters": {string(filters)}}
	if *since != "" {
		query.Set("since", *since)
	}

	response, err := proxy.internalGet(ctx, dockerEventsPath, query)
	if err != nil {
		return false, err
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body, readErr := readBoundedResponse(response, maxMetadataBody)
		if readErr != nil {
			return false, fmt.Errorf("read Docker events error: %w", readErr)
		}

		return false, dockerResponseError(response.StatusCode, body)
	}
	defer func() { _ = response.Body.Close() }()

	if onHeaders != nil {
		if err := onHeaders(); err != nil {
			return false, err
		}
	}

	if guard != nil {
		return proxy.scanEvents(ctx, since, response.Body, guard)
	}

	return proxy.readEvents(ctx, since, response.Body)
}

func (proxy *Proxy) watchReplayEpoch(ctx context.Context, guard *replayGuard) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	setup, stopSetup := context.WithTimeout(ctx, cleanupTimeout)
	defer stopSetup()

	stopHeaderTimeout := context.AfterFunc(setup, cancel)
	defer stopHeaderTimeout()

	session, err := openReplaySession(setup, proxy)
	if err != nil {
		return false, err
	}
	defer session.transport.CloseIdleConnections()

	if _, _, err := proxy.executionInventory(setup); err != nil {
		return false, err
	}

	since := replayTimestamp(session.started)

	defer guard.deactivate(proxy.activity)

	return proxy.watchFrom(ctx, &since, guard, func() error {
		if !stopHeaderTimeout() {
			return errors.New("engine event replay setup expired")
		}

		return guard.activate(setup, session, cancel, proxy.activity)
	})
}

func (proxy *Proxy) readEvents(ctx context.Context, since *string, body io.Reader) (bool, error) {
	defer proxy.activity.feedState(false)

	return proxy.scanEvents(ctx, since, body, nil)
}

func (proxy *Proxy) scanEvents(ctx context.Context, since *string, body io.Reader, guard *replayGuard) (bool, error) {
	hadEvent := false
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxEventSize)

	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}

		var event dockerEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return hadEvent, fmt.Errorf("decode Docker event: %w", err)
		}

		if err := proxy.handleContainerEvent(ctx, event); err != nil {
			return hadEvent, err
		}

		if guard == nil {
			proxy.activity.event()
		} else if err := guard.liveRecord(ctx, proxy.activity); err != nil {
			return hadEvent, err
		}

		*since = eventTimestamp(event)
		hadEvent = true
	}

	if err := scanner.Err(); err != nil {
		return hadEvent, fmt.Errorf("read Docker event stream: %w", err)
	}

	return hadEvent, io.EOF
}

func (proxy *Proxy) handleContainerEvent(ctx context.Context, event dockerEvent) error {
	action := event.Action
	if action == "" {
		action = event.Status
	}

	if event.Type != containerEventType || action == "" {
		return errors.New("unclassified Docker container event")
	}

	if action != "destroy" {
		return nil
	}

	containerID := event.Actor.ID
	if containerID == "" {
		containerID = event.ID
	}

	if containerID == "" {
		return errors.New("destroy event missing container ID")
	}

	if proxy.trust != nil {
		unlock, err := proxy.trust.LockContainerLifecycle(ctx)
		if err != nil {
			return fmt.Errorf("serialize destroyed container cleanup: %w", err)
		}
		defer unlock()
	}

	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()

	err := proxy.hostClient.Release(ctx, guestapi.PortsReleaseRequest{ContainerID: containerID})
	if proxy.trust != nil {
		err = errors.Join(err, proxy.trust.Remove(ctx, containerID))
	}

	if err != nil {
		return fmt.Errorf("release destroyed container %s: %w", containerID, err)
	}

	return nil
}

func eventTimestamp(event dockerEvent) string {
	if event.TimeNano > 0 {
		return time.Unix(0, event.TimeNano).UTC().Format(time.RFC3339Nano)
	}

	if event.Time > 0 {
		return strconv.FormatInt(event.Time, 10)
	}

	return ""
}
