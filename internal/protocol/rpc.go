// Package protocol defines the local daemon's JSON-RPC 2.0 interface.
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// Share exposes one project directory at the same path in the guest.
type Share struct {
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only"`
}

// Params selects a host VM and its initial resources.
type Params struct {
	ReplaceShares bool    `json:"replace_shares,omitempty"`
	Shares        []Share `json:"shares,omitempty"`
	IdleSeconds   uint32  `json:"idle_seconds,omitempty"`
	Name          string  `json:"name,omitempty"`
	CPUs          uint8   `json:"cpus,omitempty"`
	Memory        uint32  `json:"memory_mib,omitempty"`
}

// Host describes a daemon-owned VM and its public Docker socket.
type Host struct {
	PortErrors  []string `json:"publish_errors,omitempty"`
	Audit       string   `json:"audit,omitempty"`
	Update      bool     `json:"upgrade_available"`
	DiskBytes   int64    `json:"allocated_disk_bytes"`
	ResidentKiB int64    `json:"resident_kib,omitempty"`
	Params
	Socket  string `json:"socket"`
	Running bool   `json:"running"`
}

// Request is a local management call.
type Request struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  Params          `json:"params"`
}

// Error carries the standard RPC error code and an actionable message.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Response carries the result of one management call.
type Response struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  *[]Host         `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Call opens one connection per management request.
func Call(ctx context.Context, socket, method string, params Params) ([]Host, error) {
	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect to daemon: %w", err)
	}
	defer func() { _ = c.Close() }()

	if err := c.SetDeadline(time.Now().Add(3 * time.Minute)); err != nil {
		return nil, fmt.Errorf("set RPC deadline: %w", err)
	}

	request := Request{Version: "2.0", ID: json.RawMessage("1"), Method: method, Params: params}
	if err := json.NewEncoder(c).Encode(request); err != nil {
		return nil, fmt.Errorf("send RPC: %w", err)
	}

	var response Response
	if err := json.NewDecoder(c).Decode(&response); err != nil {
		return nil, fmt.Errorf("read RPC: %w", err)
	}

	if response.Version != "2.0" || string(response.ID) != "1" {
		return nil, errors.New("invalid daemon response")
	}

	if response.Error != nil {
		return nil, errors.New(response.Error.Message)
	}

	if response.Result == nil {
		return nil, errors.New("missing daemon result")
	}

	return *response.Result, nil
}
