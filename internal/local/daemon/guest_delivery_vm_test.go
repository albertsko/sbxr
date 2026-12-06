//go:build vm

package daemon_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/host/vmm"
	"github.com/albertsko/sbxr/internal/local/state"
	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	deliveryPeer   = "peer"
	deliveryDarwin = "darwin"
	deliveryKernel = "kernel"
	deliveryRoot   = "root.ext4"
)

//nolint:paralleltest // Real VMs share the physical host's resources.
func TestGuestDeliveryUpgradeRealVM(t *testing.T) {
	root := shortUnitVMDir(t)
	binary := installUnitVMLayout(t, root)
	server := httptest.NewServer(registry.New())
	t.Cleanup(server.Close)
	repository := strings.TrimPrefix(server.URL, "http://") + "/guest"
	images := deliveryImages(t, root, false)
	old := deliveryPublish(t, images, root, repository, "v1.2.3")
	build := exec.CommandContext(t.Context(), "go", "build", "-tags=sbxr_guest_test",
		"-ldflags=-X main.guestVersion=v1.2.3 -X main.guestDigest="+old,
		"-o", binary, "./cmd/sbxr")
	build.Dir = "../../.."

	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build release-shaped fixture: %v\n%s", err, output)
	}

	if runtime.GOOS == deliveryDarwin {
		sign := exec.CommandContext(t.Context(), "codesign", "--force", "--sign", "-",
			"--entitlements", "../../../packaging/entitlements.plist", binary)
		if output, err := sign.CombinedOutput(); err != nil {
			t.Fatalf("sign fixture: %v\n%s", err, output)
		}
	}

	for _, file := range []string{deliveryKernel, deliveryRoot, "manifest.json"} {
		if err := os.Remove(filepath.Join(root, "install", "libexec", "sbxr", file)); err != nil {
			t.Fatal(err)
		}
	}

	home, runtimeHome := filepath.Join(root, "home"), filepath.Join(root, "run")

	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"), "XDG_CACHE_HOME="+filepath.Join(root, "cache"),
		"XDG_RUNTIME_DIR="+runtimeHome, "SBXR_TEST_GUEST_REGISTRY="+repository,
		"SBXR_IMAGE_DIR=/nonexistent-release-override")
	for _, dir := range []string{home, runtimeHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Env = env

		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("sbxr %v: %v\n%s", args, err, output)
		}

		return string(output)
	}

	doctor := run("doctor", "--json")
	if !strings.Contains(doctor, "missing verified guest metadata") {
		t.Fatalf("cold doctor did not report cache miss: %s", doctor)
	}

	daemon := exec.CommandContext(t.Context(), binary, "__daemon")

	daemon.Env, daemon.Stdout, daemon.Stderr = env, t.Output(), t.Output()
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}

	store := state.NewVMs(filepath.Join(root, "state", "sbxr"))

	t.Cleanup(func() {
		_ = daemon.Process.Kill()
		_ = daemon.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		for _, hostName := range []string{unitVMHostName, deliveryPeer} {
			current, err := store.Load(ctx, hostName)
			if err != nil {
				continue
			}

			for _, process := range current.Processes {
				if state.VerifyProcess(process) != nil {
					continue
				}

				p, err := os.FindProcess(process.PID)
				if err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	socket := unitVMDaemonSocket(home, runtimeHome)
	waitUnitVMRPC(t, socket, unitVMRestartTimeout)

	var created api.HostCreateResult
	unitVMCall(t, socket, 1, api.MethodHostCreate, api.HostCreateRequest{Name: unitVMHostName}, &created)

	var started api.HostStartResult
	unitVMCall(t, socket, 2, api.MethodHostStart, api.HostStartRequest{Name: unitVMHostName}, &started)

	before, err := store.Load(t.Context(), unitVMHostName)
	if err != nil {
		t.Fatal(err)
	}

	dataPaths, err := store.Paths(unitVMHostName)
	if err != nil {
		t.Fatal(err)
	}

	dataBefore, err := os.Stat(dataPaths.DataDisk)
	if err != nil {
		t.Fatal(err)
	}

	agent := filepath.Join(unitVMRuntimeRoot(home, runtimeHome), "vms", unitVMHostName, guestapi.AgentSocketName)
	info := waitUnitVMGuest(t, agent)
	oldConfig := deliveryBootConfig(t, unitVMRuntimeRoot(home, runtimeHome), unitVMHostName)
	dockerSocket := filepath.Join(unitVMRuntimeRoot(home, runtimeHome), "hosts", unitVMHostName, "docker.sock")
	docker := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(
			t.Context(),
			"docker",
			append([]string{"--host", "unix://" + dockerSocket}, args...)...)

		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, output)
		}

		return string(output)
	}
	docker("load", "-i", filepath.Join(requiredUnitVMPath(t, "SBXR_TRUST_IMAGE_DIR"), "busybox.tar"))
	image := strings.TrimSpace(docker("images", "--format", "{{.ID}}"))
	docker("run", "--name", "persistent", "-v", "delivery:/saved", image,
		"sh", "-c", "echo persistent-file >/file; echo persistent-volume >/saved/volume")

	nextImages := deliveryImages(t, filepath.Join(root, "next"), true)

	newDigest := deliveryPublish(t, nextImages, root, repository, "v1.2.4")
	if output := run("guest", "upgrade"); !strings.Contains(output, newDigest) {
		t.Fatalf("upgrade did not report selected digest: %s", output)
	}

	if output := run("guest", "upgrade"); !strings.Contains(output, "already current") {
		t.Fatalf("equal upgrade not reported: %s", output)
	}

	after, err := store.Load(t.Context(), unitVMHostName)
	if err != nil {
		t.Fatal(err)
	}

	if fmt.Sprint(before.Processes) != fmt.Sprint(after.Processes) || waitUnitVMGuest(t, agent).BootID != info.BootID {
		t.Fatal("upgrade replaced running worker")
	}

	server.Close()

	unitVMCall(t, socket, 30, api.MethodHostCreate, api.HostCreateRequest{Name: deliveryPeer}, &created)
	unitVMCall(t, socket, 31, api.MethodHostStart, api.HostStartRequest{Name: deliveryPeer}, &started)

	peerAgent := filepath.Join(unitVMRuntimeRoot(home, runtimeHome), "vms", deliveryPeer, guestapi.AgentSocketName)
	waitUnitVMGuest(t, peerAgent)

	peerConfig := deliveryBootConfig(t, unitVMRuntimeRoot(home, runtimeHome), deliveryPeer)
	if peerConfig.Disks[0].Path == oldConfig.Disks[0].Path || peerConfig.Initramfs != oldConfig.Initramfs ||
		peerConfig.LibDir != oldConfig.LibDir {
		t.Fatalf("new peer did not use new guest with unchanged host files: %+v", peerConfig)
	}

	var stopped api.HostStopResult
	unitVMCall(t, socket, 32, api.MethodHostStop, api.HostStopRequest{Name: deliveryPeer}, &stopped)
	unitVMCall(t, socket, 3, api.MethodHostStop, api.HostStopRequest{Name: unitVMHostName}, &stopped)
	unitVMCall(t, socket, 4, api.MethodHostStart, api.HostStartRequest{Name: unitVMHostName}, &started)
	waitUnitVMGuest(t, agent)

	newConfig := deliveryBootConfig(t, unitVMRuntimeRoot(home, runtimeHome), unitVMHostName)
	if newConfig.Kernel != peerConfig.Kernel || newConfig.Disks[0].Path != peerConfig.Disks[0].Path ||
		!newConfig.Disks[0].ReadOnly || newConfig.Disks[1].Path != dataPaths.DataDisk {
		t.Fatalf("hosts did not share the selected read-only guest: %+v", newConfig)
	}

	dataAfter, err := os.Stat(dataPaths.DataDisk)
	if err != nil || !os.SameFile(dataBefore, dataAfter) {
		t.Fatalf("data disk identity changed: %v", err)
	}

	var file bytes.Buffer

	copyCommand := exec.CommandContext(
		t.Context(),
		"docker",
		"--host",
		"unix://"+dockerSocket,
		"cp",
		"persistent:/file",
		"-",
	)

	copyCommand.Stdout = &file
	if err := copyCommand.Run(); err != nil || !bytes.Contains(file.Bytes(), []byte("persistent-file")) {
		t.Fatalf("container file lost: %v", err)
	}

	if output := docker(
		"run",
		"--rm",
		"-v",
		"delivery:/saved",
		image,
		"cat",
		"/saved/volume",
	); !strings.Contains(
		output,
		"persistent-volume",
	) {
		t.Fatalf("Docker volume lost: %s", output)
	}

	if output := run(
		"doctor",
		"--json",
	); !strings.Contains(output, newDigest) ||
		!strings.Contains(output, "cache verified") {
		t.Fatalf("offline selected guest not verified: %s", output)
	}
}

func deliveryBootConfig(t *testing.T, runtimeRoot, hostName string) vmm.Config {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(runtimeRoot, "vms", hostName, "vm-config.json"))
	if err != nil {
		t.Fatal(err)
	}

	var config vmm.Config
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}

	return config
}

func deliveryImages(t *testing.T, root string, upgraded bool) string {
	t.Helper()

	images := filepath.Join(root, "images")
	source := requiredUnitVMPath(t, "SBXR_IMAGE_DIR")
	rootImage := filepath.Join(source, deliveryRoot)

	if upgraded {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}

		rootImage = filepath.Join(root, deliveryRoot)
		copyUnitVMFile(t, filepath.Join(source, deliveryRoot), rootImage, 0o600)
		// Trailing padding changes the verified root bytes without changing the ext4 filesystem.
		file, err := os.OpenFile(rootImage, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}

		_, err = file.Write(make([]byte, 4096))

		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("pad upgrade root: %v, %v", err, closeErr)
		}
	}

	for _, arch := range []string{"amd64", "arm64"} {
		dir := filepath.Join(images, "linux-"+arch)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		var sums strings.Builder

		for _, file := range []string{deliveryKernel, deliveryRoot} {
			path := filepath.Join(source, file)
			if file == deliveryRoot {
				path = rootImage
			}

			if err := os.Symlink(path, filepath.Join(dir, file)); err != nil {
				t.Fatal(err)
			}

			input, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}

			hash := sha256.New()
			_, err = io.Copy(hash, input)
			_ = input.Close()

			if err != nil {
				t.Fatal(err)
			}

			fmt.Fprintf(&sums, "%x  %s\n", hash.Sum(nil), file)
		}

		notices := []byte("Local verification fixture. Not for distribution.\n")
		if err := os.WriteFile(filepath.Join(dir, "THIRD-PARTY.md"), notices, 0o600); err != nil {
			t.Fatal(err)
		}

		fmt.Fprintf(&sums, "%x  THIRD-PARTY.md\n", sha256.Sum256(notices))

		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return images
}

func deliveryPublish(t *testing.T, images, root, repository, version string) string {
	t.Helper()

	dir := filepath.Join(root, version)

	digest, err := guestdist.Pack(t.Context(), version, images, dir)
	if err != nil {
		t.Fatal(err)
	}

	path, err := layout.FromPath(dir)
	if err != nil {
		t.Fatal(err)
	}

	hash, err := v1.NewHash(digest)
	if err != nil {
		t.Fatal(err)
	}

	top, err := path.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}

	index, err := top.ImageIndex(hash)
	if err != nil {
		t.Fatal(err)
	}

	tag, err := name.NewTag(repository + ":" + guestdist.UpgradeTag)
	if err != nil {
		t.Fatal(err)
	}

	if err := remote.WriteIndex(tag, index, remote.WithContext(t.Context())); err != nil {
		t.Fatal(err)
	}

	return digest
}
