package daemon

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/albertsko/sbxr/internal/local/unixpeer"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

// ErrAmbiguous means a start request was written but its result could not be established.
var ErrAmbiguous = errors.New("daemon start result is unknown")

// ErrResponseTooLarge means the daemon reply exceeded the client response limit.
var ErrResponseTooLarge = errors.New("daemon response exceeds 1 MiB")

// Probe checks authenticated daemon availability without inspecting VM hosts.
func (c Client) Probe(ctx context.Context) (string, error) {
	return c.request(ctx, http.MethodGet, "/v1/status", nil, nil, nil)
}

// Observe returns the version of any authenticated daemon reply.
// Older daemons answer unknown routes, including /v1/status, with an error that carries their version.
func (c Client) Observe(ctx context.Context) (string, error) {
	version, err := c.Probe(ctx)
	if version != "" {
		return version, nil
	}

	return "", err
}

// Client connects to the daemon in Run.
type Client struct{ Run string }

// List returns inventory and the responding daemon's version.
func (c Client) List(ctx context.Context) ([]Entry, string, error) {
	var entries []Entry

	version, err := c.request(ctx, http.MethodGet, "/v1/vms", nil, &entries, nil)
	if err == nil && entries == nil {
		return nil, version, errors.New("daemon list response must be an array")
	}

	return entries, version, err
}

// Start waits for guest readiness and reports workload failures with status.
func (c Client) Start(ctx context.Context, name string, ports *[]vm.Port) (proto.Status, error) {
	if err := paths.ValidateVMName(name); err != nil {
		return proto.Status{}, fmt.Errorf("daemon start: %w", err)
	}

	var result StartResult

	_, err := c.request(ctx, http.MethodPost, "/v1/vms/"+name+"/start", StartRequest{Ports: ports}, &result, nil)
	if err != nil {
		return result.Status, err
	}

	if result.Status.State != "running" {
		return result.Status, fmt.Errorf("%w: daemon start response missing running VM status", ErrAmbiguous)
	}

	if result.Error != "" {
		return result.Status, errors.New(result.Error)
	}

	return result.Status, nil
}

// Detach requests replacement only of the expected daemon version.
func (c Client) Detach(ctx context.Context, expectedVersion string) error {
	if expectedVersion == "" {
		return errors.New("detach requires an expected version")
	}

	_, err := c.request(ctx, http.MethodPost, "/v1/detach", nil, nil,
		http.Header{"If-Match": {`"` + expectedVersion + `"`}})

	return err
}

var errVersionChanged = errors.New("daemon version changed or detach already requested")

func (c Client) request(
	ctx context.Context, method, endpoint string, body, result any, headers http.Header,
) (version string, err error) {
	var written atomic.Bool

	definitive := false

	if method == http.MethodPost && strings.HasSuffix(endpoint, "/start") {
		// A partial write can also leave the server acting on the request.
		//nolint:exhaustruct_v5 // Only request-write completion affects start ambiguity.
		trace := &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { written.Store(true) }}
		ctx = httptrace.WithClientTrace(ctx, trace)
	}

	defer func() {
		if err != nil && written.Load() && !definitive {
			err = fmt.Errorf("%w: %w", ErrAmbiguous, err)
		}
	}()

	socket := filepath.Join(c.Run, "daemon.sock")
	if err := paths.CheckSocketPath(socket); err != nil {
		return "", fmt.Errorf("daemon socket: %w", err)
	}

	var data []byte

	if body != nil {
		var err error

		data, err = json.Marshal(body)
		if err != nil {
			return "", fmt.Errorf("encode daemon request: %w", err)
		}

		if len(data) > 64<<10 {
			return "", errors.New("daemon request exceeds 64 KiB")
		}
	}
	//nolint:exhaustruct_v5 // Unix-only transport has no proxy and uses HTTP/1.1 defaults.
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := unixpeer.DialContext(ctx, socket)
		if err != nil {
			return nil, fmt.Errorf("dial daemon: %w", err)
		}

		return conn, nil
	}}
	defer transport.CloseIdleConnections()

	request, err := http.NewRequestWithContext(ctx, method, "http://daemon"+endpoint, bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("create daemon request: %w", err)
	}

	maps.Copy(request.Header, headers)

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	//nolint:exhaustruct_v5 // Caller cancellation and a boot-sized timeout bound requests.
	client := &http.Client{
		Transport:     transport,
		Timeout:       90 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("daemon request: %w", err)
	}

	defer func() { _ = response.Body.Close() }()

	version = response.Header.Get("X-Sbxr-Version")
	if version == "" {
		return "", errors.New("daemon response missing version header X-Sbxr-Version")
	}

	if response.StatusCode == http.StatusPreconditionFailed {
		definitive = true
		return version, errVersionChanged
	}

	expectedStatus := http.StatusOK
	if endpoint == "/v1/detach" {
		expectedStatus = http.StatusAccepted
	}

	if response.StatusCode != expectedStatus {
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		if readErr != nil {
			return version, fmt.Errorf("read daemon rejection: %w", readErr)
		}

		definitive = true

		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &failure) == nil && failure.Error != "" {
			return version, fmt.Errorf("daemon: %s: %s", response.Status, failure.Error)
		}

		return version, fmt.Errorf("daemon: %s: %s", response.Status, data)
	}

	data, err = io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return version, fmt.Errorf("read daemon response: %w", err)
	}

	if len(data) > 1<<20 {
		return version, ErrResponseTooLarge
	}

	if result != nil {
		if err := json.Unmarshal(data, result); err != nil {
			return version, fmt.Errorf("decode daemon response: %w", err)
		}
	}

	return version, nil
}
