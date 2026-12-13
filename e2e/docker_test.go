package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	host "github.com/albertsko/sbxr/internal/host/runtime"
)

func TestDockerService(t *testing.T) {
	t.Parallel()

	image := os.Getenv("SBXR_E2E_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set SBXR_E2E_DOCKER_IMAGE to the local Ubuntu and Docker archive")
	}

	const name = "services"

	cli := lifecycle(t)
	cli.run(t, 0, "add", name, "--archive", image, "--disk", "8GiB", "--mem", "2GiB")
	cli.cleanup(t, name)
	tcp, udp := loopbackAddresses(t)
	cli.run(t, 0, configCommand, name, "--docker", "--egress", "none", "-p", tcp+":8080/tcp", "-p", udp+":8081/udp")
	cli.run(t, 0, "start", name)

	checkServices(t, cli)

	probe, err := os.ReadFile(filepath.Join(cli.root, "probe"))
	if err != nil {
		t.Fatal(err)
	}

	var data bytes.Buffer

	files := tar.NewWriter(&data)
	write(t, files, "probe", probe)

	if err := files.Close(); err != nil {
		t.Fatal(err)
	}

	// Target the disposable VM explicitly, never a user's Docker context.
	socket := host.DockerPath(filepath.Join(cli.root, "state", "sbxr"), name)
	docker := func(input *bytes.Buffer, args ...string) string {
		t.Helper()

		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()

		cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", "unix://" + socket}, args...)...)

		cmd.Env = []string{"HOME=" + cli.root, "DOCKER_CONFIG=" + cli.root + "/.docker", "PATH=/usr/bin:/bin"}
		if input != nil {
			cmd.Stdin = input
		}

		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %q: %v: %s", args, err, out)
		}

		return strings.TrimSpace(string(out))
	}

	const tag = "sbxr-test:local"

	docker(&data, "import", "-", tag)
	docker(nil, "volume", "create", "persist")
	docker(nil, "create", "--name", "nested", "--pull=never", tag, probePath, "inside")
	docker(nil, "run", "-d", "--name", "echo", "--pull=never", "-p", "8080:8080", "-p", "8081:8081/udp", tag, probePath, "network", "echo")

	deadline := time.Now().Add(10 * time.Second)
	for docker(nil, "logs", "echo") != "ready" {
		if time.Now().After(deadline) {
			t.Fatal("nested echo server did not start")
		}

		time.Sleep(50 * time.Millisecond)
	}

	checkTCP(t, tcp)
	checkUDP(t, udp)

	for boot := range 2 {
		if boot > 0 {
			cli.run(t, 0, "stop", name)
			cli.run(t, 0, "start", name)
			checkServices(t, cli)
		}

		if out := docker(nil, "start", "-a", "nested"); out != "inside" {
			t.Fatalf("nested output: %q", out)
		}

		docker(nil, "volume", "inspect", "persist")
		docker(nil, "image", "inspect", tag)
	}

	cli.env = append(cli.env, "DOCKER_CONTEXT=", "DOCKER_CONFIG="+cli.root+"/.docker", "DOCKER_HOST=unix://"+socket)
	cli.run(t, 0, "add", "local", "--from-docker", tag, "--disk", "256MiB", "--mem", "512MiB")
	cli.cleanup(t, "local")
	cli.run(t, 0, "stop", name)
	cli.run(t, 0, "start", "local")
	cli.probe(t, "local", "offline", "offline")
	cli.run(t, 0, "stop", "local")
}

func checkServices(t *testing.T, cli lifecycleCLI) {
	t.Helper()

	// On nested KVM, containerd and Docker can each take over 30 seconds to start.
	cli.runWithin(t, 4*time.Minute, 0, execCommand, "--", "/bin/sh", "-ec", `
		timeout 45 sh -c 'until test -S /run/systemd/private; do sleep .1; done'
		test "$(cat /proc/1/comm)" = systemd
		timeout 180 systemctl is-system-running --wait
		systemctl is-active --quiet docker
		systemctl is-active --quiet containerd
		for package in docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin; do
			grep -q "^$package[[:space:]]" /usr/share/sbxr-packages.tsv
		done`)
}
