package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/local/vmstore"
	"github.com/albertsko/sbxr/internal/vm"
)

//nolint:paralleltest // daemonTestStore isolates process environment.
func TestListEmptyJSONSucceeds(t *testing.T) {
	daemonTestStore(t)

	var output bytes.Buffer

	err := run([]string{"vm", "ls", "--json"}, &output, io.Discard)
	if err != nil || strings.TrimSpace(output.String()) != "[]" {
		t.Fatalf("empty list: error=%v output=%q", err, output.String())
	}
}

func TestListTableHeaderAndRows(t *testing.T) {
	//nolint:usetesting // macOS Unix sockets require a short isolated HOME.
	root, err := os.MkdirTemp("/tmp", "sx-table-")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	store := vmstore.Store{State: filepath.Join(root, "state", "sbxr"), Run: filepath.Join(root, "run", "sbxr")}

	config := vm.DefaultConfig(vm.Image{Ref: "fixture", Digest: "sha256:" + strings.Repeat("a", 64)}, runtime.GOARCH)

	config.DiskGiB = 1

	config.Ports = []vm.Port{{HostAddr: "::1", HostPort: 8080, GuestPort: 80, Proto: "tcp"}}
	for _, name := range []string{"zebra", "alpha"} {
		config.Autostart = name == "alpha"
		if err := store.Create(name, config, func(string, *os.File) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}

	var output bytes.Buffer
	if err := run([]string{"vm", "ls"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")

	want := []string{
		"NAME STATE WORKLOAD AUTOSTART IMAGE PORTS",
		"alpha stopped none true fixture [::1]:8080:80/tcp",
		"zebra stopped none false fixture [::1]:8080:80/tcp",
	}
	if len(lines) != len(want) {
		t.Fatalf("table=%q", output.String())
	}

	for index, line := range lines {
		if got := strings.Join(strings.Fields(line), " "); got != want[index] {
			t.Fatalf("row %d=%q want=%q", index, got, want[index])
		}
	}
}

func TestPortOverrideCommit(t *testing.T) {
	for _, test := range []struct {
		args      []string
		wantError string
	}{
		{[]string{"-p", "8080:80", "--clear-ports"}, "cannot combine"},
		{[]string{"-p", "8080:80/invalid"}, "protocol"},
	} {
		t.Run(strings.Join(test.args, " "), func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "absent")
			t.Setenv("XDG_STATE_HOME", state)

			err := run(append([]string{"vm", "start", "example"}, test.args...), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("override validation: %v", err)
			}

			if _, err := os.Stat(state); !os.IsNotExist(err) {
				t.Fatalf("validation created state: %v", err)
			}
		})
	}
}

func TestPortOverrideFlags(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		args []string
		want *[]vm.Port
	}{
		{nil, nil},
		{[]string{"--clear-ports"}, &[]vm.Port{}},
		{[]string{"-p", "8080:80", "-p", "127.0.0.2:5353:53/udp"}, &[]vm.Port{
			{HostAddr: "127.0.0.1", HostPort: 8080, GuestPort: 80, Proto: "tcp"},
			{HostAddr: "127.0.0.2", HostPort: 5353, GuestPort: 53, Proto: "udp"},
		}},
	} {
		command := lifecycleCommands()[0]
		if err := command.ParseFlags(test.args); err != nil {
			t.Fatal(err)
		}

		got, err := requestedPorts(command)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Fatalf("flags %v: %+v %v; want %+v", test.args, got, err, test.want)
		}
	}
}
