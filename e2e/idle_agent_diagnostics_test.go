package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

const (
	activityMethod = "Activity"
	peerMethod     = "Activity.EnginePeers"
)

type idleConnectionEvidence struct {
	combined *uint32
	direct   *uint32
}

// This failure-only reader mirrors the four read-only control methods in internal/proto/guestapi.
func logIdleAgentDiagnostics(t *testing.T, status idleObservation) {
	t.Helper()

	root := filepath.Join(environmentValue(e2eSuite.env, "HOME"), ".sbxr", "run")
	if runtime.GOOS == linuxOS {
		root = filepath.Join(environmentValue(e2eSuite.env, "XDG_RUNTIME_DIR"), "sbxr")
	}

	path := filepath.Join(root, "vms", e2eSuite.primaryHost, "agent.sock")

	ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
	defer cancel()

	var physical, cachedGuest int

	for _, item := range status.Host.Idle.Activity {
		switch item.Kind {
		case "docker_connections":
			physical = item.Count
		case "guest_docker_connections":
			cachedGuest = item.Count
		}
	}

	processes := make(map[string][]int)

	for _, p := range status.Host.Processes {
		switch p.Name {
		case "vm", "netkeep":
			processes[p.Name] = append(processes[p.Name], p.PID)
		default:
			processes["other"] = append(processes["other"], p.PID)
		}
	}

	t.Logf(
		"idle evidence timeout status: physical_docker_connections=%d cached_guest_docker_connections=%d "+
			"supervised_processes=%v (not socket owners)",
		physical,
		cachedGuest,
		processes,
	)

	for i := range 2 {
		var observed idleConnectionEvidence

		for _, method := range []string{activityMethod, peerMethod, "Activity.ShellScopes", "Activity.Units"} {
			start := time.Now()
			value, err := readIdleAgentDiagnostic(ctx, path, method, &observed)
			t.Logf(
				"idle evidence sample=%d method=%s start=%s elapsed=%s result=%s error=%v",
				i+1,
				method,
				start.UTC().Format(time.RFC3339Nano),
				time.Since(start),
				value,
				err,
			)
		}

		if observed.combined != nil && observed.direct != nil {
			t.Logf(
				"idle evidence sample=%d guest_combined=%d private_direct=%d difference=%d "+
					"(sequential, not an atomic public count); holder=unknown",
				i+1,
				*observed.combined,
				*observed.direct,
				int64(*observed.combined)-int64(*observed.direct),
			)
		} else {
			t.Logf("idle evidence sample=%d connection comparison unavailable; holder=unknown", i+1)
		}

		if i == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func readIdleAgentDiagnostic(
	parent context.Context,
	path, method string,
	observed *idleConnectionEvidence,
) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancel()

	var dialer net.Dialer

	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return "", fmt.Errorf("dial existing agent socket: %w", err)
	}
	defer conn.Close()

	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return "", fmt.Errorf("set agent deadline: %w", err)
	}

	var frames bytes.Buffer
	for _, payload := range []string{
		`{"version":1,"stream":"control"}`,
		`{"id":1,"method":"` + method + `","params":{}}`,
	} {
		frames.Write([]byte{0, 0, 0, byte(len(payload))}) // The four fixed requests are each smaller than 256 bytes.
		frames.WriteString(payload)
	}

	if _, err := frames.WriteTo(conn); err != nil {
		return "", fmt.Errorf("write control frames: %w", err)
	}

	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return "", fmt.Errorf("read control frame length: %w", err)
	}

	n := binary.BigEndian.Uint32(header[:])
	if n == 0 || n > 16<<10 {
		return "", fmt.Errorf("invalid diagnostic reply length: %d", n)
	}

	raw := make([]byte, n)
	if _, err := io.ReadFull(conn, raw); err != nil {
		return "", fmt.Errorf("read control payload: %w", err)
	}

	var response struct {
		ID     int            `json:"id"`
		Result jsontext.Value `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.ID != 1 {
		return "", errors.New("invalid diagnostic response envelope")
	}

	if response.Error != nil {
		return "", fmt.Errorf(
			"guest error %s: %s",
			diagnosticLabel(response.Error.Code),
			diagnosticLabel(response.Error.Message),
		)
	}

	if method == activityMethod {
		return formatIdleActivity(response.Result, observed)
	}

	var fields map[string]uint32
	if err := json.Unmarshal(response.Result, &fields); err != nil {
		return "", errors.New("invalid diagnostic counts")
	}

	result, err := diagnosticCounts(fields, method)
	if err == nil && method == peerMethod {
		observed.direct = new(fields["direct"])
	}

	return result, err
}

func formatIdleActivity(raw jsontext.Value, observed *idleConnectionEvidence) (string, error) {
	var activity struct {
		Version  uint16            `json:"version"`
		Boot     string            `json:"boot_id"`
		Epoch    uint64            `json:"observer_epoch"`
		Sequence uint64            `json:"sequence"`
		Complete bool              `json:"complete"`
		Reason   string            `json:"reason"`
		Counts   map[string]uint32 `json:"counts"`
	}
	if err := json.Unmarshal(raw, &activity); err != nil || !bootPattern.MatchString(activity.Boot) {
		return "", errors.New("invalid Activity payload or boot identity")
	}

	counts, err := diagnosticCounts(activity.Counts, "Activity")
	if err != nil {
		return "", err
	}

	observed.combined = new(activity.Counts["guest_docker_connections"])

	return fmt.Sprintf(
		"version=%d boot=%s epoch=%d seq=%d complete=%t reason=%q counts=%s",
		activity.Version,
		activity.Boot,
		activity.Epoch,
		activity.Sequence,
		activity.Complete,
		diagnosticLabel(activity.Reason),
		counts,
	), nil
}

func diagnosticCounts(fields map[string]uint32, method string) (string, error) {
	var keys []string

	switch method {
	case activityMethod:
		keys = []string{
			"guest_docker_connections",
			"containers",
			"builds",
			"buildkit_sessions",
			"exec",
			"attach",
			"host_shell",
		}
	case peerMethod:
		keys = []string{"direct"}
	case "Activity.ShellScopes":
		keys = []string{"populated"}
	case "Activity.Units":
		keys = []string{"count", "transient", "changed", "pending"}
	default:
		return "", errors.New("unknown diagnostic method")
	}

	allowed := make(map[string]uint32, len(keys))
	for _, key := range keys {
		value, ok := fields[key]
		if !ok {
			return "", fmt.Errorf("missing diagnostic counter %s", key)
		}

		allowed[key] = value
	}

	return fmt.Sprint(allowed), nil
}

// Never echo unrecognized guest strings, remote error messages, or raw frames.
func diagnosticLabel(value string) string {
	switch value {
	case "",
		"internal",
		"unknown_method",
		"invalid_request",
		"public_history_unavailable",
		"public_admission_unclassified",
		"event_feed_unavailable",
		"engine_inventory_unavailable",
		"inventory_changed",
		"build_history_unavailable",
		"build_executor_inventory_unavailable",
		"shell_scope_unavailable",
		"unit_observer_unavailable",
		"private_ingress_unavailable",
		"incomplete_observation",
		"guest boot identity unavailable",
		"guest proxy observation unavailable",
		"guest unit observation unavailable",
		"shell scope inventory is unavailable",
		"private engine peer inventory unavailable":
		return value
	default:
		return "unrecognized"
	}
}
