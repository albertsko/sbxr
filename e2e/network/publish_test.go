package network_test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/fixture"
	"github.com/albertsko/sbxr/internal/vm"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

func TestPublishSavedPorts(t *testing.T) {
	t.Parallel()
	host := fixture.NewVM(t)
	ref := publishEchoImage(t, echoArchive(t))
	host.MustRun(t, "vm", "create", "publish", "--image", ref, "--disk-gib", "1", "--memory-mib", "256")
	tcp := unusedHostPort(t)
	udp := tcp
	udp.Proto = "udp"

	editVMConfig(t, host, "publish", func(config *vm.Config) { config.Ports = []vm.Port{tcp, udp} })
	host.StopOnCleanup(t, "publish")
	host.MustRun(t, "vm", "start", "publish")
	waitEcho(t, func() (string, error) { return host.Command(t, "vm", "exec", "publish", "--", "/echo", "ready") })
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
	first := unusedHostPort(t)

	occupied, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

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
	published := unusedHostPort(t)
	unpublished := unusedHostPort(t)
	unpublished.GuestPort = unpublished.HostPort

	editVMConfig(t, host, "nested", func(config *vm.Config) { config.Ports = []vm.Port{published} })
	host.StopOnCleanup(t, "nested")
	host.MustRun(t, "vm", "start", "nested")
	socket := publishDockerSocket(host)

	waitEcho(t, func() (string, error) {
		output, err := publishDocker(t, socket, nil, "info")
		if err == nil {
			return "ready", nil
		}

		return output, err
	})
	mustPublishDocker(t, socket, archive, "import", "--change", `ENTRYPOINT ["/echo"]`, "-", "publish-echo")
	mustPublishDocker(t, socket, nil, "run", "-d", "--name", "echo", "-p", "19100:19100", "-p",
		strconv.Itoa(int(unpublished.GuestPort))+":19100", "publish-echo")
	waitEcho(t, func() (string, error) { return publishDocker(t, socket, nil, "exec", "echo", "/echo", "ready") })
	assertPublishedTCP(t, published, "nested Docker bridge")

	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", publishedAddress(unpublished))
	if err == nil {
		conn.Close()
		t.Fatal("guest-only Docker publish exposed a host listener")
	}

	host.MustRun(t, "vm", "stop", "nested")
}

func unusedHostPort(t *testing.T) vm.Port {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	return vm.Port{
		HostAddr:  "127.0.0.1",
		HostPort:  uint16(listener.Addr().(*net.TCPAddr).Port),
		GuestPort: 19100,
		Proto:     "tcp",
	}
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

func publishEchoImage(t *testing.T, archive []byte) string {
	t.Helper()

	layer, err := tarball.LayerFromOpener(
		func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(archive)), nil },
	)
	if err != nil {
		t.Fatal(err)
	}

	image, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	config.Architecture, config.OS = runtime.GOARCH, "linux"
	config.Config.Entrypoint = []string{"/echo"}

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(server.Close)

	ref, err := name.NewTag(strings.TrimPrefix(server.URL, "http://") + "/echo:latest")
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.Write(ref, image, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	return ref.Name()
}

func publishDockerSocket(host fixture.VM) string {
	for _, value := range host.Env {
		if runtime.GOOS == "darwin" && strings.HasPrefix(value, "HOME=") {
			return filepath.Join(strings.TrimPrefix(value, "HOME="), ".sbxr", "run", "vms", "nested", "docker.sock")
		}

		if runtime.GOOS == "linux" && strings.HasPrefix(value, "XDG_RUNTIME_DIR=") {
			return filepath.Join(strings.TrimPrefix(value, "XDG_RUNTIME_DIR="), "sbxr", "vms", "nested", "docker.sock")
		}
	}

	return ""
}

func publishDocker(t *testing.T, socket string, input []byte, args ...string) (string, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	command := exec.CommandContext(ctx, "docker", args...)

	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "DOCKER_") {
			command.Env = append(command.Env, value)
		}
	}

	command.Env = append(command.Env, "DOCKER_HOST=unix://"+socket)
	command.Stdin = bytes.NewReader(input)
	output, err := command.CombinedOutput()

	return string(output), err
}

func mustPublishDocker(t *testing.T, socket string, input []byte, args ...string) {
	t.Helper()

	output, err := publishDocker(t, socket, input, args...)
	if err != nil {
		t.Fatalf("docker %v: %v %s", args, err, output)
	}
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
