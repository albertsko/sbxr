package agent

import (
	"encoding/json/v2"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto"
	"github.com/albertsko/sbxr/internal/vm"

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

func TestNormalControlInitializesEmptyWorkload(t *testing.T) {
	t.Parallel()
	server := New(Config{Workload: workload.New(t.TempDir(), nil)})
	config := vm.DefaultConfig(vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)

	encoded, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	params, err := json.Marshal(proto.Initialize{Name: "demo", Config: encoded})
	if err != nil {
		t.Fatal(err)
	}

	response := server.dispatch(t.Context(), guestapi.Request{ID: 1, Method: proto.WorkloadInitialize, Params: params})
	if response.Error != nil {
		t.Fatalf("initialize: %#v", response.Error)
	}

	var status proto.Status
	if err := json.Unmarshal(response.Result, &status); err != nil {
		t.Fatal(err)
	}

	if status.State != "running" || status.Workload != "none" {
		t.Fatalf("ready = %#v", status)
	}

	response = server.dispatch(t.Context(), guestapi.Request{ID: 2, Method: proto.WorkloadStatus, Params: []byte("{}")})
	if response.Error != nil {
		t.Fatalf("status: %#v", response.Error)
	}
}

func TestNormalControlRejectsLegacyProcesses(t *testing.T) {
	t.Parallel()

	server := New(Config{Workload: workload.New(t.TempDir(), nil)})
	for _, method := range []guestapi.Method{guestapi.MethodInfo, guestapi.MethodShutdown} {
		response := server.dispatch(t.Context(), guestapi.Request{ID: 1, Method: method, Params: []byte("{}")})
		if response.Error == nil || !strings.Contains(response.Error.Message, "not available until exec lands") {
			t.Fatalf("%s: %#v", method, response)
		}
	}
}

func TestNormalStopAcknowledgesBeforePowerOff(t *testing.T) {
	t.Parallel()
	supervisor := workload.New(t.TempDir(), nil)
	supervisor.Start(t.Context(), "demo", vm.ImageConfig{})

	poweredOff := make(chan struct{})
	server := New(Config{Workload: supervisor, PowerOff: func() { close(poweredOff) }})

	client, guest := net.Pipe()
	defer client.Close()
	defer guest.Close()

	done := make(chan error, 1)
	go func() { done <- server.serveConn(t.Context(), guest) }()

	if err := guestapi.WriteFrame(
		client,
		guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: guestapi.StreamControl},
	); err != nil {
		t.Fatal(err)
	}

	if err := guestapi.WriteFrame(
		client,
		guestapi.Request{ID: 1, Method: proto.WorkloadStop, Params: []byte("{}")},
	); err != nil {
		t.Fatal(err)
	}

	select {
	case <-poweredOff:
		t.Fatal("powered off before acknowledgement")
	default:
	}

	var response guestapi.Response
	if err := guestapi.ReadFrame(client, &response); err != nil {
		t.Fatal(err)
	}

	if response.Error != nil {
		t.Fatalf("stop = %#v", response.Error)
	}

	select {
	case <-poweredOff:
	case <-time.After(time.Second):
		t.Fatal("stop did not power off")
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNormalControlRejectsLegacyStreams(t *testing.T) {
	t.Parallel()

	for _, stream := range []guestapi.StreamKind{guestapi.StreamShell, guestapi.StreamShellResize} {
		t.Run(string(stream), func(t *testing.T) {
			t.Parallel()
			server := New(Config{Workload: workload.New(t.TempDir(), nil)})

			client, guest := net.Pipe()
			defer client.Close()

			done := make(chan error, 1)

			go func() { defer guest.Close(); done <- server.serveConn(t.Context(), guest) }()

			if err := client.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}

			setup := &guestapi.ShellSetup{SessionID: strings.Repeat("a", 32)}
			if stream == guestapi.StreamShell {
				setup.Rows = 24
				setup.Columns = 80
			}

			if err := guestapi.WriteFrame(
				client,
				guestapi.Hello{Version: guestapi.ProtocolVersion, Stream: stream, Shell: setup},
			); err != nil {
				t.Fatal(err)
			}

			var response guestapi.ShellResizeResult
			if err := guestapi.ReadFrame(client, &response); err != nil {
				t.Fatal(err)
			}

			if response.Error != "not available until exec lands" {
				t.Fatalf("stream rejection = %q", response.Error)
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
