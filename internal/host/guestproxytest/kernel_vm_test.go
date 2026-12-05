//go:build vm

package guestproxytest

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

func TestKernelAcceptance(t *testing.T) { //nolint:paralleltest // Owns a real VM.
	env := loadVMEnvironment(t)
	work := shortVMDirectory(t)
	hostSocket := filepath.Join(work, guestapi.HostSocketName)
	api := newTestHostAPI(t, hostSocket)

	api.start(t.Context())
	defer api.stop()

	vm := startProxyVM(t, env, work, hostSocket)
	waitForProxyGuest(t, vm)
	docker := testDockerCommand{t: t, path: requiredExecutable(t, "docker"), socket: vm.dockerSocket}
	cache := os.Getenv("SBXR_TRUST_IMAGE_DIR")

	for archive, tag := range map[string]string{
		"busybox": "kernel-busybox", "alpine": "kernel-alpine", "dind": "kernel-dind-image",
	} {
		ref := loadImageSourceArchive(t, docker, filepath.Join(cache, archive+".tar"))
		docker.run(nil, "tag", ref, tag)
	}

	docker.run(nil, "create", "--name", "fixture", "kernel-alpine")
	docker.run(nil, "cp", filepath.Join(env.repository, "e2e", "testdata", "kernel"), "fixture:/kernel")
	docker.run(nil, "cp", filepath.Join(cache, "foreign"), "fixture:/kernel/foreign")
	docker.run(nil, "cp", filepath.Join(cache, "seccomp"), "fixture:/kernel/seccomp")

	output := runGuestShell(
		t,
		vm.agent,
		"set -e\ndocker cp fixture:/kernel /tmp/kernel-acceptance\nbash /tmp/kernel-acceptance/accept.sh",
	)
	if dir := os.Getenv("SBXR_VM_ARTIFACT_DIR"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "kernel-acceptance.log"), []byte(output), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	data, err := os.ReadFile(filepath.Join(env.imageDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}

	var manifest struct {
		Release string `json:"kernel_release"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}

	if got := markerValue(t, output, "KERNEL_ACCEPTANCE="); got == "" || got != manifest.Release {
		t.Fatalf("guest release %q, manifest %q:\n%s", got, manifest.Release, output)
	}

	// A libkrun guest reboot exits the worker. A later demand starts a fresh worker.
	runGuestShell(t, vm.agent, "systemctl --no-block reboot")

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	waitVMExit(ctx, t, vm)
}
