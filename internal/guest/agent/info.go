package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

type dockerHTTPClient struct {
	client *http.Client
}

func newDockerHTTPClient(socketPath string, timeout time.Duration) *dockerHTTPClient {
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		baseTransport = &http.Transport{}
	}

	transport := baseTransport.Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}
	transport.ResponseHeaderTimeout = timeout
	transport.DisableKeepAlives = true

	return &dockerHTTPClient{
		client: &http.Client{
			Transport:     transport,
			CheckRedirect: nil,
			Jar:           nil,
			Timeout:       timeout,
		},
	}
}

func (c *dockerHTTPClient) CloseIdleConnections() {
	c.client.CloseIdleConnections()
}

func (s *Server) info(ctx context.Context) (guestapi.InfoResponse, error) {
	bootID, err := readBootID(s.config.BootIDPath)
	if err != nil {
		return guestapi.InfoResponse{}, err
	}

	release, err := kernelRelease()
	if err != nil {
		return guestapi.InfoResponse{}, err
	}

	systemdState, systemdFailures, err := s.systemdState(ctx)
	if err != nil {
		return guestapi.InfoResponse{}, err
	}

	return guestapi.InfoResponse{
		BootID:          bootID,
		KernelRelease:   release,
		SystemdState:    systemdState,
		SystemdFailures: systemdFailures,
		DockerReady:     s.dockerReady(ctx),
	}, nil
}

func readBootID(path string) (string, error) {
	value, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read guest boot ID: %w", err)
	}

	bootID := strings.TrimSpace(string(value))
	if bootID == "" || strings.ContainsAny(bootID, "\r\n") {
		return "", errors.New("guest boot ID is empty or contains a newline")
	}

	return bootID, nil
}

func (s *Server) systemdState(ctx context.Context) (string, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.config.InformationWait)
	defer cancel()

	// #nosec G204 -- Systemctl is trusted startup configuration, never protocol input.
	command := exec.CommandContext(ctx, s.config.Systemctl, "is-system-running")
	output, err := command.Output()

	state := strings.TrimSpace(string(output))
	if state == "" {
		if err != nil {
			return "", nil, fmt.Errorf("read systemd state: %w", err)
		}

		return "", nil, errors.New("systemctl returned an empty system state")
	}

	if state != "degraded" {
		return state, nil, nil
	}

	// #nosec G204 -- Systemctl is trusted startup configuration, never protocol input.
	command = exec.CommandContext(ctx, s.config.Systemctl, "--failed", "--no-legend", "--plain", "--no-pager")

	output, err = command.Output()
	if err != nil {
		return "", nil, fmt.Errorf("list failed systemd units: %w", err)
	}

	var failures []string

	for line := range strings.Lines(string(output)) {
		if failure := strings.TrimSpace(line); failure != "" {
			failures = append(failures, failure)
		}
	}

	if len(failures) == 0 {
		return "", nil, errors.New("systemd is degraded but reported no failed units")
	}

	return state, failures, nil
}

func (s *Server) dockerReady(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, s.config.InformationWait)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return false
	}

	response, err := s.dockerClient.client.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(response.Body, 16))
	if err != nil {
		return false
	}

	return response.StatusCode == http.StatusOK && bytes.Equal(bytes.TrimSpace(body), []byte("OK"))
}
