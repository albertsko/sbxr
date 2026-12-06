package main

import (
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestHostRowsShowRestartRequired(t *testing.T) {
	t.Parallel()

	rows := hostRows([]api.Host{{State: api.HostStateFailed, Failure: "restart required: stop and start this host"}})
	if !strings.Contains(rows[0][1], "restart required") {
		t.Fatalf("host table hides restart instruction: %v", rows)
	}
}
