// Package daemon discovers VM hosts and defines the local daemon protocol.
package daemon

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/albertsko/sbxr/internal/host/network"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"
)

// Entry combines persistent metadata with the live host status.
type Entry struct {
	Name string `json:"name"`
	proto.Status
	Autostart bool              `json:"autostart"`
	Image     string            `json:"image"`
	Ports     []string          `json:"ports"`
	Version   string            `json:"version"`
	Error     string            `json:"error"`
	DNS       *network.DNSState `json:"dns,omitzero"`
}

// StartRequest distinguishes reused ports from an explicitly empty override.
type StartRequest struct {
	Ports *[]vm.Port `json:"ports,omitzero"`
}

// StartResult retains running VM status when workload launch fails.
type StartResult struct {
	Status proto.Status `json:"status"`
	Error  string       `json:"error"`
}

// DecodeStart reads one bounded, strict start request.
func DecodeStart(reader io.Reader) (StartRequest, error) {
	data, err := io.ReadAll(io.LimitReader(reader, (64<<10)+1))
	if err != nil {
		return StartRequest{}, fmt.Errorf("read start request: %w", err)
	}

	if len(data) > 64<<10 {
		return StartRequest{}, errors.New("start request exceeds 64 KiB")
	}

	var request *StartRequest
	if err := json.Unmarshal(data, &request, json.RejectUnknownMembers(true)); err != nil {
		return StartRequest{}, fmt.Errorf("decode start request: %w", err)
	}

	if request == nil {
		return StartRequest{}, errors.New("start request must be an object")
	}

	return *request, nil
}
