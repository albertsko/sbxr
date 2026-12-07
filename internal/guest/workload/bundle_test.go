package workload_test

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/albertsko/sbxr/internal/guest/workload"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"github.com/albertsko/sbxr/internal/vm"
)

const (
	imageWorkDir = "/work"
	probeCommand = "/probe"
	rootUser     = "0:0"
)

type runtimeConfig struct {
	Process struct {
		Args []string
		Env  []string
		Cwd  string
		User struct {
			UID            uint32
			GID            uint32
			AdditionalGids []uint32
		}
	}
	Hostname string
	Root     struct{ Path string }
	Linux    struct {
		Namespaces  []struct{ Type string }
		CgroupsPath string
	}
	Mounts []struct {
		Destination, Type, Source string
		Options                   []string
	}
}

func readBundle(t *testing.T, root string, image vm.ImageConfig, args []string) runtimeConfig {
	t.Helper()

	data, err := workload.Bundle(root, "demo", image, args)
	if err != nil {
		t.Fatal(err)
	}

	var got runtimeConfig
	if err := json.Unmarshal(data, &got, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}

	return got
}

func TestBundlePreservesImageProcess(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "work"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := readBundle(
		t,
		root,
		vm.ImageConfig{
			Entrypoint: []string{probeCommand},
			Cmd:        []string{"a b", ""},
			Env:        []string{"EMPTY=", "SPACE=a b"},
			User:       "123:456",
			WorkingDir: imageWorkDir,
		},
		nil,
	)
	if !reflect.DeepEqual(got.Process.Args, []string{probeCommand, "a b", ""}) {
		t.Fatalf("args = %#v", got.Process.Args)
	}

	if got.Process.User.UID != 123 || got.Process.User.GID != 456 {
		t.Fatalf("user = %#v", got.Process.User)
	}

	if got.Process.Cwd != imageWorkDir {
		t.Fatalf("cwd = %q", got.Process.Cwd)
	}

	if !reflect.DeepEqual(got.Process.Env, []string{"EMPTY=", "SPACE=a b"}) {
		t.Fatalf("env = %#v", got.Process.Env)
	}
}

func TestBundleDelegatesVMPrivileges(t *testing.T) {
	t.Parallel()
	got := readBundle(t, t.TempDir(), vm.ImageConfig{User: rootUser}, []string{probeCommand})

	names := make([]string, 0, len(got.Linux.Namespaces))
	for _, ns := range got.Linux.Namespaces {
		names = append(names, ns.Type)
	}

	if !reflect.DeepEqual(names, []string{"pid", "mount", "ipc", "uts", "cgroup"}) {
		t.Fatalf("namespaces = %v", names)
	}

	if got.Linux.CgroupsPath != "/sbxr/workload" {
		t.Fatalf("cgroup = %q", got.Linux.CgroupsPath)
	}

	mounts := map[string]struct {
		source, kind string
		options      []string
	}{}
	for _, mount := range got.Mounts {
		mounts[mount.Destination] = struct {
			source, kind string
			options      []string
		}{mount.Source, mount.Type, mount.Options}
	}

	for _, dest := range []string{"/sys", "/sys/fs/cgroup", "/run", "/proc", "/dev", "/dev/pts", "/tmp"} {
		m, ok := mounts[dest]
		if !ok {
			t.Fatalf("missing mount %s", dest)
		}

		for _, opt := range m.options {
			if opt == "ro" {
				t.Fatalf("read-only %s", dest)
			}
		}
	}

	if mounts["/run"].source != "/run/workload" {
		t.Fatalf("/run = %#v", mounts["/run"])
	}

	if !reflect.DeepEqual(mounts["/run/sbxr"].options, []string{"rbind", "ro", "nosuid", "nodev", "noexec"}) {
		t.Fatalf("reserved runtime = %#v", mounts["/run/sbxr"])
	}
}

func TestBundleIdentityAndCwd(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, user, cwd string
		uid, gid        uint32
		groups          []uint32
		invalid         bool
	}{
		{name: "default", cwd: "/", groups: []uint32{}},
		{name: "numeric", user: "999", uid: 999, groups: []uint32{}},
		{name: "named", user: "alice", uid: 123, gid: 456, groups: []uint32{789}},
		{name: "named_group", user: "alice:staff", uid: 123, gid: 789, groups: []uint32{}},
		{name: "numeric_passwd", user: "123", uid: 123, gid: 456, groups: []uint32{789}},
		{name: "invalid_user", user: "missing", invalid: true},
		{name: "invalid_group", user: "alice:missing", invalid: true},
		{name: "overflow", user: "4294967296", invalid: true},
		{name: "negative", user: "-1", invalid: true},
		{name: "relative_cwd", user: rootUser, cwd: "work", invalid: true},
		{name: "missing_cwd", user: rootUser, cwd: "/missing", invalid: true},
		{name: "file_cwd", user: rootUser, cwd: "/etc/passwd", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(
				filepath.Join(root, "etc", "passwd"),
				[]byte("alice:x:123:456::/:/bin/sh\n"),
				0o644,
			); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(
				filepath.Join(root, "etc", "group"),
				[]byte("users:x:456:alice\nstaff:x:789:alice\n"),
				0o644,
			); err != nil {
				t.Fatal(err)
			}

			data, err := workload.Bundle(
				root,
				"demo",
				vm.ImageConfig{User: tc.user, WorkingDir: tc.cwd},
				[]string{probeCommand, ""},
			)
			if tc.invalid {
				if err == nil {
					t.Fatal("accepted invalid identity/cwd")
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			var got runtimeConfig
			if err := json.Unmarshal(data, &got, json.MatchCaseInsensitiveNames(true)); err != nil {
				t.Fatal(err)
			}

			if got.Process.User.UID != tc.uid || got.Process.User.GID != tc.gid ||
				!reflect.DeepEqual(got.Process.User.AdditionalGids, tc.groups) {
				t.Fatalf("user = %#v", got.Process.User)
			}

			if got.Process.Cwd != "/" {
				t.Fatalf("cwd = %q", got.Process.Cwd)
			}
		})
	}
}

func TestPrepareConfinesResolver(t *testing.T) {
	t.Parallel()

	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing_etc", true: "symlink_resolver"}[symlink], func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()

			outside := filepath.Join(t.TempDir(), "untouched")
			if err := os.WriteFile(outside, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}

			if symlink {
				if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(outside, filepath.Join(root, "etc", "resolv.conf")); err != nil {
					t.Fatal(err)
				}
			}

			if err := workload.Prepare(root, "demo"); err != nil {
				t.Fatal(err)
			}

			for name, want := range map[string]string{"hostname": "demo\n", "resolv.conf": "nameserver 10.200.0.1\n"} {
				got, err := os.ReadFile(filepath.Join(root, "etc", name))
				if err != nil || string(got) != want {
					t.Fatalf("%s = %q, %v", name, got, err)
				}
			}

			got, err := os.ReadFile(outside)
			if err != nil || string(got) != "original" {
				t.Fatalf("escaped image: %q, %v", got, err)
			}
		})
	}
}

func TestNumericIdentityDoesNotResolveAsName(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(
		filepath.Join(root, "etc", "passwd"),
		[]byte("123:x:987:654::/:/bin/sh\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "etc", "group"), []byte("456:x:321:\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := readBundle(t, root, vm.ImageConfig{User: "123:456"}, []string{probeCommand})
	if got.Process.User.UID != 123 || got.Process.User.GID != 456 {
		t.Fatalf("numeric identity resolved as name: %#v", got.Process.User)
	}
}

func TestBundleCapabilitiesAndRootedSymlinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "real", "work"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("/real/work", filepath.Join(root, "work")); err != nil {
		t.Fatal(err)
	}

	data, err := workload.Bundle(root, "demo", vm.ImageConfig{WorkingDir: imageWorkDir}, []string{probeCommand})
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Hostname string
		Process  struct{ Capabilities map[string][]string }
		Linux    struct{ Seccomp any }
	}
	if err := json.Unmarshal(data, &got, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}

	if got.Hostname != "demo" || got.Linux.Seccomp != nil {
		t.Fatalf("hostname/security = %#v", got)
	}

	for _, set := range []string{"bounding", "effective", "inheritable", "permitted", "ambient"} {
		caps := got.Process.Capabilities[set]
		if len(caps) != 41 || !slices.Contains(caps, "CAP_SYS_ADMIN") || !slices.Contains(caps, "CAP_NET_ADMIN") {
			t.Fatalf("%s capabilities = %v", set, caps)
		}
	}
}

func TestCwdResolvesSymlinksBeforeParentComponents(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		inside, outside bool
		wantOK          bool
	}{
		{name: "valid_target_parent", inside: true, wantOK: true},
		{name: "invalid_target_parent", outside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "one", "two"), 0o755); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink("/one/two", filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}

			if tc.inside {
				if err := os.Mkdir(filepath.Join(root, "one", "work"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			if tc.outside {
				if err := os.Mkdir(filepath.Join(root, "work"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			_, err := workload.Bundle(root, "demo", vm.ImageConfig{WorkingDir: "/link/../work"}, []string{probeCommand})
			if (err == nil) != tc.wantOK {
				t.Fatalf("cwd outcome: %v, want valid=%t", err, tc.wantOK)
			}
		})
	}
}

func TestBundleRejectsEmptyEffectiveArgs(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {}} {
		if _, err := workload.Bundle(t.TempDir(), "demo", vm.ImageConfig{}, args); err == nil {
			t.Fatalf("accepted empty effective args: %#v", args)
		}
	}
}

func TestResolverUsesGuestGateway(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := workload.Prepare(root, "demo"); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(root, "etc", "resolv.conf"))
	if err != nil {
		t.Fatal(err)
	}

	if want := "nameserver " + guestapi.GatewayIPv4 + "\n"; string(data) != want {
		t.Fatalf("resolver = %q, want %q", data, want)
	}
}

func TestCwdRejectsFileBeforeParentComponent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := workload.Bundle(
		root,
		"demo",
		vm.ImageConfig{WorkingDir: "/file/../"},
		[]string{probeCommand},
	); err == nil {
		t.Fatal("accepted traversal through regular file")
	}
}
