package dockerproxy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

const (
	pinnedReplayEngine = "29.10.1"
	// The timestamp parser accepts signed seconds plus a positive nanosecond fraction.
	// This is math.MinInt64 nanoseconds, so no representable event can trip loadBufferedEvents' lower bound.
	replayPath = "/v1.52/events?since=-9223372037.145224192&until=0"
)

// One transport socket identifies this dockerd lifetime, unlike /info.ID which survives restart.
type replaySession struct {
	transport *http.Transport
	before    []replayRecord
	started   time.Time
}

func openReplaySession(ctx context.Context, proxy *Proxy) (*replaySession, error) {
	transport := proxy.newTransport()
	transport.MaxConnsPerHost = 1

	var used atomic.Bool

	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !used.CompareAndSwap(false, true) {
			return nil, errors.New("engine event replay connection changed")
		}

		return proxy.dialDocker(ctx, network, address)
	}
	session := &replaySession{transport: transport, before: nil, started: time.Time{}}

	started, err := session.engineTime(ctx)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}

	session.before, err = session.ring(ctx)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}

	// Take the ordering baseline before T0: publishers timestamp outside the ring lock.
	session.started, err = session.engineTime(ctx)
	if err != nil || session.started.Before(started) {
		transport.CloseIdleConnections()

		return nil, errors.Join(errors.New("cannot establish engine replay clock"), err)
	}

	return session, nil
}

func (s *replaySession) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, fmt.Errorf("create event replay request: %w", err)
	}

	resp, err := s.transport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("read Docker event replay: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()

		return nil, fmt.Errorf("engine event replay HTTP status %d", resp.StatusCode)
	}

	return resp, nil
}

func (s *replaySession) engineTime(ctx context.Context) (time.Time, error) {
	resp, err := s.get(ctx, "/v1.52/info")
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := readBoundedResponse(resp, maxMetadataBody)
	if err != nil {
		return time.Time{}, err
	}

	var info struct {
		ServerVersion string
		SystemTime    time.Time
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return time.Time{}, fmt.Errorf("decode engine replay clock: %w", err)
	}

	if info.ServerVersion != pinnedReplayEngine || info.SystemTime.Unix() <= 0 {
		return time.Time{}, errors.New("unsupported engine replay version or clock")
	}

	return info.SystemTime, nil
}

func (s *replaySession) ring(ctx context.Context) ([]replayRecord, error) {
	// On the pinned engine until=0 selects the finite historical route, but has no upper bound in the ring.
	resp, err := s.get(ctx, replayPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.ContentLength < 0 && (len(resp.TransferEncoding) != 1 || resp.TransferEncoding[0] != "chunked") {
		return nil, errors.New("unframed event replay cannot certify clean EOF")
	}

	return readReplayRing(resp.Body)
}

func (s *replaySession) advance(ctx context.Context) (uint64, error) {
	now, err := s.engineTime(ctx)
	if err != nil {
		return 0, err
	}

	if now.Before(s.started) {
		return 0, errors.New("engine event replay clock regressed")
	}

	next, err := s.ring(ctx)
	if err != nil {
		return 0, err
	}

	s.started = now

	return s.consume(next)
}

func (s *replaySession) consume(next []replayRecord) (uint64, error) {
	added, covered := replayDelta(s.before, next)
	if !covered {
		return 0, errors.New("engine event replay lost its ordering anchor")
	}

	s.before = next

	var changes uint64

	for _, record := range added {
		if record.work {
			changes++
		}
	}

	return changes, nil
}

func replayTimestamp(t time.Time) string {
	return strconv.FormatInt(t.Unix(), 10) + fmt.Sprintf(".%09d", t.Nanosecond())
}
