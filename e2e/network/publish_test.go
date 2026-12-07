package network_test

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

func TestPublishSavedPorts(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.ArchiveImage(t, echoArchive(t), v1.Config{Entrypoint: []string{echoExecutable}})
	defer shutdown()

	host.MustRun(t, "vm", "create", "publish", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	tcp, release := reserveHostPort(t)
	release()

	udp := tcp
	udp.Proto = "udp"

	editVMConfig(t, host, "publish", func(config *vm.Config) { config.Ports = []vm.Port{tcp, udp} })
	host.StopOnCleanup(t, "publish")
	host.MustRun(t, "vm", "start", "publish")
	waitEcho(
		t,
		func() (string, error) { return host.Command(t, "vm", "exec", "publish", "--", echoExecutable, "ready") },
	)
	assertPublishedTCP(t, tcp, "half-close request")

	var workers sync.WaitGroup
	for _, nonce := range []string{"peer-one", "peer-two"} {
		workers.Go(func() {
			conn, err := (&net.Dialer{}).DialContext(t.Context(), "udp", publishedAddress(udp))
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()

			conn.SetDeadline(time.Now().Add(5 * time.Second))

			if _, err := conn.Write([]byte(nonce)); err != nil {
				t.Error(err)
				return
			}

			response := make([]byte, 256)

			n, err := conn.Read(response)
			if err != nil || string(response[:n]) != "reply:"+nonce {
				t.Errorf("UDP reply %q: %v", response[:n], err)
			}
		})
	}

	workers.Wait()
	host.MustRun(t, "vm", "stop", "publish")
}

func TestPublishConflict(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.WorkloadImage(t)
	defer shutdown()

	host.MustRun(t, "vm", "create", "conflict", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	first, releaseFirst := reserveHostPort(t)

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	releaseFirst()

	second := first
	second.HostPort = uint16(occupied.Addr().(*net.TCPAddr).Port)

	editVMConfig(t, host, "conflict", func(config *vm.Config) { config.Ports = []vm.Port{first, second} })
	path := filepath.Join(host.State, "vms", "conflict", "vm.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	console := filepath.Join(host.State, "vms", "conflict", "console.log")
	if err := os.WriteFile(console, []byte("before boot"), 0o600); err != nil {
		t.Fatal(err)
	}

	host.StopOnCleanup(t, "conflict")

	output, err := host.Command(t, "vm", "start", "conflict")
	if err == nil || !strings.Contains(output, "publish tcp") {
		t.Fatalf("bind conflict: %v %s", err, output)
	}

	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("config changed on bind failure: %v", err)
	}

	data, err := os.ReadFile(console)
	if err != nil || string(data) != "before boot" {
		t.Fatalf("boot began on bind failure: %v %q", err, data)
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", publishedAddress(first))
	if err != nil {
		t.Fatalf("first port leaked: %v", err)
	}

	listener.Close()

	done := make(chan error, 1)

	go func() {
		conn, err := occupied.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()

		_, err = conn.Write([]byte("still listening"))
		done <- err
	}()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", occupied.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(5 * time.Second))

	data, err = io.ReadAll(conn)
	if err != nil || string(data) != "still listening" {
		t.Fatalf("occupying socket damaged: %v %q", err, data)
	}

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPublishNestedDocker(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)
	archive := echoArchive(t)

	ref, shutdown := fixture.UpstreamImage(t, "SBXR_E2E_DOCKER", func(config *v1.Config) {
		config.Entrypoint = []string{"/bin/sh", "-c"}
		config.Cmd = []string{
			"mount -t tmpfs tmpfs /run && exec dockerd --host=unix:///var/run/docker.sock --storage-driver=vfs",
		}
	})
	defer shutdown()

	host.MustRun(t, "vm", "create", "nested", "--image", ref, "--disk-gib", "4", "--memory-mib", "1024")
	published, releasePublished := reserveHostPort(t)
	unpublished, releaseUnpublished := reserveHostPort(t)

	releasePublished()
	releaseUnpublished()

	unpublished.GuestPort = unpublished.HostPort

	editVMConfig(t, host, "nested", func(config *vm.Config) { config.Ports = []vm.Port{published} })
	host.StopOnCleanup(t, "nested")
	host.MustRun(t, "vm", "start", "nested")
	socket := fixture.DockerSocket(host, "nested")

	fixture.WaitDocker(t, host, "nested", socket)
	fixture.MustDocker(t, socket, archive, "import", "--change", `ENTRYPOINT ["/echo"]`, "-", "publish-echo")
	fixture.MustDocker(t, socket, nil, "run", "-d", "--name", "echo", "-p", "19100:19100", "-p",
		strconv.Itoa(int(unpublished.GuestPort))+":19100", "publish-echo")
	waitEcho(
		t,
		func() (string, error) {
			return fixture.DockerCommand(t, socket, nil, "exec", "echo", echoExecutable, "ready")
		},
	)
	assertPublishedTCP(t, published, "nested Docker bridge")

	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", publishedAddress(unpublished))
	if err == nil {
		conn.Close()
		t.Fatal("guest-only Docker publish exposed a host listener")
	}

	host.MustRun(t, "vm", "stop", "nested")
}

func reserveHostPort(t *testing.T) (vm.Port, func()) {
	t.Helper()

	for range 100 {
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}

		udp, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp4", listener.Addr().String())
		if err != nil {
			listener.Close()
			continue
		}

		release := func() { listener.Close(); udp.Close() }
		t.Cleanup(release)

		return vm.Port{
			HostAddr:  "127.0.0.1",
			HostPort:  uint16(listener.Addr().(*net.TCPAddr).Port),
			GuestPort: 19100,
			Proto:     "tcp",
		}, release
	}

	t.Fatal("could not reserve a port available for both TCP and UDP")

	return vm.Port{}, nil
}

func publishedAddress(port vm.Port) string {
	return net.JoinHostPort(port.HostAddr, strconv.Itoa(int(port.HostPort)))
}

func assertPublishedTCP(t *testing.T, port vm.Port, request string) {
	t.Helper()

	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", publishedAddress(port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	conn.SetDeadline(time.Now().Add(5 * time.Second))

	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}

	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}

	response, err := io.ReadAll(conn)
	if err != nil || string(response) != "reply:"+request {
		t.Fatalf("TCP response %q: %v", response, err)
	}
}

func waitEcho(t *testing.T, check func() (string, error)) {
	t.Helper()

	deadline := time.Now().Add(40 * time.Second)

	for {
		output, err := check()
		if err == nil && strings.TrimSpace(output) == "ready" {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("service not ready: %v %s", err, output)
		}

		time.Sleep(100 * time.Millisecond)
	}
}

func echoArchive(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()

	source, binary := filepath.Join(dir, "main.go"), filepath.Join(dir, "echo")
	if err := os.WriteFile(source, []byte(publishEchoSource), 0o600); err != nil {
		t.Fatal(err)
	}

	command := exec.CommandContext(t.Context(), "go", "build", "-o", binary, source)

	command.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build echo: %v %s", err, output)
	}

	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	var buffer bytes.Buffer

	archive := tar.NewWriter(&buffer)
	if err := archive.WriteHeader(&tar.Header{Name: "echo", Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}

	if _, err := archive.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}

	return buffer.Bytes()
}

const publishEchoSource = `package main
import("context"; "fmt"; "io"; "net"; "os")
func main(){
 if len(os.Args)>1 && os.Args[1]=="ready" {
  data,err:=os.ReadFile("/ready"); if err!=nil { panic(err) }; fmt.Print(string(data)); return
 }
 tcp,err:=(&net.ListenConfig{}).Listen(context.Background(),"tcp4",":19100"); if err!=nil { panic(err) }
 udp,err:=(&net.ListenConfig{}).ListenPacket(context.Background(),"udp4",":19100"); if err!=nil { panic(err) }
 go func(){
  for {
   conn,err:=tcp.Accept(); if err!=nil{return}
   go func(){
    defer conn.Close(); data,err:=io.ReadAll(conn)
    if err==nil{conn.Write(append([]byte("reply:"),data...))}
   }()
  }
 }()
 go func(){
  data:=make([]byte,65535)
  for{n,peer,err:=udp.ReadFrom(data); if err!=nil{return}; udp.WriteTo(append([]byte("reply:"),data[:n]...),peer)}
 }()
 if err:=os.WriteFile("/ready",[]byte("ready"),0600); err!=nil{panic(err)}
 select{}
}
`

func TestPublishCLI(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)

	ref, shutdown := fixture.ArchiveImage(t, echoArchive(t), v1.Config{Entrypoint: []string{echoExecutable}})
	defer shutdown()

	host.MustRun(t, "vm", "create", "ports", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	host.StopOnCleanup(t, "ports")
	first, releaseFirst := reserveHostPort(t)
	second, releaseSecond := reserveHostPort(t)

	releaseFirst()
	releaseSecond()

	udp := first
	udp.Proto = "udp"
	host.MustRun(t, "vm", "start", "ports", "-p", first.String(), "-p", udp.String())
	wantCLIPorts(t, host, []vm.Port{first, udp}, "running")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "ports", "--", echoExecutable, "ready") })
	assertPublishedTCP(t, first, "repeat")
	assertPublishedUDP(t, udp, "repeat UDP")
	host.MustRun(t, "vm", "stop", "ports")
	wantCLIPorts(t, host, []vm.Port{first, udp}, "stopped")
	host.MustRun(t, "vm", "start", "ports", "-p", second.String())
	wantCLIPorts(t, host, []vm.Port{second}, "running")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "ports", "--", echoExecutable, "ready") })
	assertPublishedTCP(t, second, "replace")
	wantClosedPort(t, first)
	host.MustRun(t, "vm", "stop", "ports")
	configPath := filepath.Join(host.State, "vms", "ports", "vm.json")

	beforeReuse, err := os.Stat(configPath)
	if err != nil {
		t.Fatal(err)
	}

	host.MustRun(t, "vm", "start", "ports")

	afterReuse, err := os.Stat(configPath)
	if err != nil || !os.SameFile(beforeReuse, afterReuse) || beforeReuse.ModTime() != afterReuse.ModTime() {
		t.Fatalf("reuse rewrote config: %v", err)
	}

	wantCLIPorts(t, host, []vm.Port{second}, "running")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "ports", "--", echoExecutable, "ready") })
	assertPublishedTCP(t, second, "reuse")
	host.MustRun(t, "vm", "stop", "ports")

	output, err := host.Command(t, "vm", "start", "ports", "--clear-ports", "-p", first.String())
	if err == nil || !strings.Contains(output, "cannot combine") {
		t.Fatalf("conflicting flags: %v %s", err, output)
	}

	wantCLIPorts(t, host, []vm.Port{second}, "stopped")
	wantClosedPort(t, first)
	occupied, releaseOccupied := reserveHostPort(t)

	output, err = host.Command(t, "vm", "start", "ports", "-p", first.String(), "-p", occupied.String())
	if err == nil || !strings.Contains(output, "publish tcp") {
		t.Fatalf("bind failure: %v %s", err, output)
	}

	releaseOccupied()
	wantCLIPorts(t, host, []vm.Port{second}, "stopped")
	wantClosedPort(t, first)

	broken := host

	broken.Binary = filepath.Join(t.TempDir(), "sbxr")
	if err := os.Link(host.Binary, broken.Binary); err != nil {
		t.Fatal(err)
	}

	if output, err := broken.Command(t, "vm", "start", "ports", "-p", first.String()); err == nil {
		t.Fatalf("missing boot payload accepted: %s", output)
	}

	wantCLIPorts(t, host, []vm.Port{second}, "stopped")
	wantClosedPort(t, first)

	editVMConfig(t, host, "ports", func(config *vm.Config) { config.Image.Config.Entrypoint = []string{"/missing"} })

	output, err = host.Command(t, "vm", "start", "ports", "-p", first.String())
	if err == nil || !strings.Contains(output, "workload failed") {
		t.Fatalf("failed entrypoint: %v %s", err, output)
	}

	wantCLIPorts(t, host, []vm.Port{first}, "running")
	host.MustRun(t, "vm", "stop", "ports")
	editVMConfig(
		t,
		host,
		"ports",
		func(config *vm.Config) { config.Image.Config.Entrypoint = []string{echoExecutable} },
	)
	host.MustRun(t, "vm", "start", "ports")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "ports", "--", echoExecutable, "ready") })
	assertPublishedTCP(t, first, "repaired workload")
	host.MustRun(t, "vm", "stop", "ports")
	host.MustRun(t, "vm", "start", "ports", "--clear-ports")
	wantCLIPorts(t, host, []vm.Port{}, "running")
	wantClosedPort(t, first)
	host.MustRun(t, "vm", "stop", "ports")
	wantCLIPorts(t, host, []vm.Port{}, "stopped")

	results := make(chan struct {
		port vm.Port
		err  error
	}, 2)
	for _, port := range []vm.Port{first, second} {
		go func() {
			_, err := host.Command(t, "vm", "start", "ports", "-p", port.String())
			results <- struct {
				port vm.Port
				err  error
			}{port, err}
		}()
	}

	one, two := <-results, <-results
	if (one.err == nil) == (two.err == nil) {
		t.Fatalf("concurrent starts: %v, %v", one.err, two.err)
	}

	winner, loser := one.port, two.port
	if one.err != nil {
		winner, loser = two.port, one.port
	}

	wantCLIPorts(t, host, []vm.Port{winner}, "running")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "ports", "--", echoExecutable, "ready") })
	assertPublishedTCP(t, winner, "lock owner")
	wantClosedPort(t, loser)
	host.MustRun(t, "vm", "stop", "ports")
}

func wantCLIPorts(t *testing.T, host fixture.VM, want []vm.Port, state string) {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(host.State, "vms", "ports", "vm.json"))
	if err != nil {
		t.Fatal(err)
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(config.Ports, want) {
		t.Fatalf("saved ports = %v; want %v", config.Ports, want)
	}

	var entries []struct {
		Name  string   `json:"name"`
		State string   `json:"state"`
		Ports []string `json:"ports"`
	}

	output := host.MustRun(t, "vm", "ls", "--json")
	if err := json.Unmarshal([]byte(output), &entries); err != nil {
		t.Fatal(err)
	}

	specs := make([]string, 0, len(want))
	for _, port := range want {
		specs = append(specs, port.String())
	}

	if len(entries) != 1 || entries[0].Name != "ports" || entries[0].State != state ||
		!slices.Equal(entries[0].Ports, specs) {
		t.Fatalf("list JSON: %s; want state=%s ports=%v", output, state, specs)
	}

	output = host.MustRun(t, "vm", "ls")

	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "PORTS") {
		t.Fatalf("list table: %s", output)
	}

	fields := strings.Fields(lines[1])
	if len(fields) < 5 || fields[1] != state {
		t.Fatalf("table state: %s", output)
	}

	if len(want) == 0 {
		if len(fields) != 5 {
			t.Fatalf("nonempty PORTS column: %s", output)
		}
	} else if len(fields) != 6 || fields[5] != strings.Join(specs, ",") {
		t.Fatalf("table ports: %s", output)
	}
}

func wantClosedPort(t *testing.T, port vm.Port) {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", publishedAddress(port))
	if err != nil {
		t.Fatalf("port still bound: %v", err)
	}

	listener.Close()
}

const echoExecutable = "/echo"

func assertPublishedUDP(t *testing.T, port vm.Port, request string) {
	t.Helper()

	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "udp", publishedAddress(port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}

	response := make([]byte, 256)

	n, err := conn.Read(response)
	if err != nil || string(response[:n]) != "reply:"+request {
		t.Fatalf("UDP response %q: %v", response[:n], err)
	}
}
