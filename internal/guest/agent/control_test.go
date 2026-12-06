package agent

import (
	"encoding/json/v2"
	"path/filepath"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestSystemdShutdownAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goarch string
		want   string
	}{
		{goarch: "amd64", want: "reboot"},
		{goarch: "arm64", want: "poweroff"},
	}

	for _, tt := range tests {
		t.Run(tt.goarch, func(t *testing.T) {
			t.Parallel()

			if got := systemdShutdownAction(tt.goarch); got != tt.want {
				t.Errorf("systemdShutdownAction(%q) = %q, want %q", tt.goarch, got, tt.want)
			}
		})
	}
}

func TestShutdownDispatchAcknowledgesBeforeSystemctl(t *testing.T) {
	t.Parallel()

	params, err := json.Marshal(guestapi.ShutdownRequest{})
	if err != nil {
		t.Fatal(err)
	}

	server := New(Config{
		Logger:          nil,
		MaxConnections:  0,
		BootIDPath:      "",
		DockerSocket:    "",
		Shell:           "",
		Systemctl:       filepath.Join(t.TempDir(), "must-not-run"),
		InformationWait: 0,
	})

	response := server.dispatch(t.Context(), guestapi.Request{
		ID:     1,
		Method: guestapi.MethodShutdown,
		Params: params,
	})
	if response.Error != nil {
		t.Fatalf("shutdown response error = %#v", response.Error)
	}

	var result guestapi.ShutdownResponse
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}

	if !result.Accepted {
		t.Fatal("shutdown response is not accepted")
	}
}
