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
	Action string `json:"Action"`
	Status string `json:"status"`
	ID     string `json:"id"`
	Actor  struct {
		ID string `json:"ID"`
	} `json:"Actor"`
	Time     int64 `json:"time"`
	TimeNano int64 `json:"timeNano"`
}

func (proxy *Proxy) watchEvents(ctx context.Context) {
	// A retained event can witness a new subscription without creating an engine object.
	since := "1"
	backoff := eventReconnectStart
	reconnecting := false

	for ctx.Err() == nil {
		if reconnecting {
			if err := proxy.reconcilePorts(ctx); err != nil {
				proxy.logger.DebugContext(ctx, "reconcile published ports after Docker event reconnect", logKeyError, err)
			}
		}

		hadEvent, err := proxy.watchEventsOnce(ctx, &since)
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
	response, err := proxy.internalGet(ctx, "/containers/json", url.Values{"all": {"1"}})
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return fmt.Errorf("read Docker container list: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return dockerResponseError(response.StatusCode, body)
	}

	var containers []struct {
		ID     string `json:"Id"`
		Mounts []struct {
			Source string `json:"Source"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal(body, &containers); err != nil {
		return fmt.Errorf("decode Docker container list: %w", err)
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

	reconcileCtx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()

	err = proxy.hostClient.Reconcile(reconcileCtx, guestapi.PortsReconcileRequest{
		ContainerIDs: containerIDs,
	})
	if err != nil {
		err = fmt.Errorf("reconcile published ports: %w", err)
	}

	if proxy.trust != nil {
		err = errors.Join(err, proxy.trust.Reconcile(reconcileCtx, containerMounts))
	}

	return err
}

func (proxy *Proxy) watchEventsOnce(ctx context.Context, since *string) (bool, error) {
	filters, err := json.Marshal(map[string][]string{
		"type": {"container"},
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

	return proxy.readEvents(ctx, since, response.Body)
}

func (proxy *Proxy) readEvents(ctx context.Context, since *string, body io.Reader) (bool, error) {
	defer proxy.activity.feedState(false)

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

		// Moby 29.10.1 subscribes after flushing headers but before encoding even buffered events.
		// Only a classified record from this stream proves that the next inventory starts after subscription.
		proxy.activity.event()
		*since = eventTimestamp(event)
		hadEvent = true
	}

	if err := scanner.Err(); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return hadEvent, nil
		}

		return hadEvent, fmt.Errorf("read Docker event stream: %w", err)
	}

	return hadEvent, io.EOF
}

func (proxy *Proxy) handleContainerEvent(ctx context.Context, event dockerEvent) error {
	action := event.Action
	if action == "" {
		action = event.Status
	}

	if event.Type != "container" || action == "" {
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
