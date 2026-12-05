package bootfiles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimePayload(t *testing.T) {
	t.Parallel()

	const null = "/dev/null"

	run := t.TempDir()
	if err := Install(run); err != nil {
		t.Fatal(err)
	}

	files := map[string]string{
		"systemd/system/sbxr-guest.service": `[Unit]
Description=sbxr guest agent
Before=sbxr-docker-proxy.service

[Service]
Type=exec
ExecStart=/run/sbxr/sbxr-guest
Restart=always
RestartSec=1s
TimeoutStopSec=10s

[Install]
WantedBy=multi-user.target
`,
		"systemd/system/sbxr-docker-proxy.service": `[Unit]
Description=sbxr guest Docker API proxy
Requires=docker.service sbxr-guest.service
After=docker.service sbxr-guest.service

[Service]
Type=exec
ExecStart=/run/sbxr/sbxr-guest proxy
Restart=always
RestartSec=1s
TimeoutStopSec=10s
UMask=0007

[Install]
WantedBy=multi-user.target
`,
		"systemd/system/docker.service.d/sbxr.conf": `[Service]
ExecStart=
ExecStart=/run/sbxr/sbxr-guest dockerd
`,
		"systemd/system/docker.socket.d/sbxr.conf": `[Socket]
ListenStream=
ListenStream=/run/sbxr/dockerd.sock
SocketMode=0600
SocketUser=root
SocketGroup=root
RemoveOnStop=yes
`,
		"systemd/system/var.mount.d/sbxr.conf": `[Unit]
# The /var overlay uses upper and work directories on /sbxr/data.
After=sbxr-data.mount

[Mount]
# Detach the initramfs-mounted overlay after its dependent services and child mounts stop.
LazyUnmount=yes
`,
		"systemd/network/20-sbxr.network": `[Match]
MACAddress=5a:94:ef:e4:0c:ee

[Link]
MTUBytes=1500
RequiredForOnline=no

[Network]
DHCP=no
IPv6AcceptRA=no
LinkLocalAddressing=no
Address=10.200.0.2/24
Address=fd00:5b58::2/64
Gateway=10.200.0.1
Gateway=fd00:5b58::1
DNS=10.200.0.1
DNS=fd00:5b58::1
`,
	}
	links := map[string]string{
		"systemd/system/multi-user.target.wants/sbxr-guest.service":        "../sbxr-guest.service",
		"systemd/system/multi-user.target.wants/sbxr-docker-proxy.service": "../sbxr-docker-proxy.service",
		"systemd/system/multi-user.target.wants/systemd-networkd.service": "/usr/lib/systemd/system/" +
			"systemd-networkd.service",
		"systemd/system/getty.target":          null,
		"systemd/system/getty@.service":        null,
		"systemd/system/serial-getty@.service": null,
	}

	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(run, name))
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != want {
			t.Errorf("%s: unexpected payload %q", name, got)
		}
	}

	for name, want := range links {
		got, err := os.Readlink(filepath.Join(run, name))
		if err != nil || got != want {
			t.Errorf("%s: link = %q, %v; want %q", name, got, err, want)
		}
	}

	err := filepath.WalkDir(run, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if file == run {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect installed entry: %w", err)
		}

		if entry.IsDir() && info.Mode().Perm() != 0o755 {
			t.Errorf("%s: directory mode %v", file, info.Mode())
		}

		if entry.IsDir() {
			return nil
		}

		name, err := filepath.Rel(run, file)
		if err != nil {
			return fmt.Errorf("relative installed path: %w", err)
		}

		if _, ok := links[name]; ok {
			return nil
		}

		if _, ok := files[name]; !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
			t.Errorf("%s: unexpected file or mode %v", file, info.Mode())
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
