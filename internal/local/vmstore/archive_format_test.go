package vmstore

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	archiveTestARM64    = "arm64"
	archiveTestAMD64    = "amd64"
	archiveTestRISCV64  = "riscv64"
	archiveTestNull     = "null"
	archiveTestDigest   = "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	archiveTestManifest = `{"version":1,"boot_abi":1,"arch":"arm64","config":{"size":1,"sha256":"` +
		archiveTestDigest + `"},"disk":{"size":68719476736,"sha256":"` +
		archiveTestDigest + `"}}`
)

func TestArchiveManifest(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"valid", archiveTestManifest, true},
		{"maximum sizes", strings.ReplaceAll(
			strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"size":1048576,`),
			"68719476736", "1099511627776"), true},
		{"host mismatch", strings.ReplaceAll(archiveTestManifest, archiveTestARM64, archiveTestAMD64), false},
		{"unsupported arch", strings.ReplaceAll(archiveTestManifest, archiveTestARM64, archiveTestRISCV64), false},
		{"version", strings.ReplaceAll(archiveTestManifest, `"version":1`, `"version":2`), false},
		{"ABI", strings.ReplaceAll(archiveTestManifest, `"boot_abi":1`, `"boot_abi":2`), false},
		{"zero config", strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"size":0,`), false},
		{"negative disk", strings.ReplaceAll(archiveTestManifest, "68719476736", "-1"), false},
		{"zero disk", strings.ReplaceAll(archiveTestManifest, "68719476736", "0"), false},
		{"negative config", strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"size":-1,`), false},
		{"large config", strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"size":1048577,`), false},
		{"large disk", strings.ReplaceAll(archiveTestManifest, "68719476736", "1099511627777"), false},
		{"overflow", strings.ReplaceAll(archiveTestManifest, "68719476736", "9223372036854775808"), false},
		{"uppercase hash", strings.ReplaceAll(archiveTestManifest, "ba7816", "BA7816"), false},
		{"short hash", strings.Replace(archiveTestManifest, archiveTestDigest, "sha256:abc", 1), false},
		{"disk hash", strings.Replace(archiveTestManifest,
			`"disk":{"size":68719476736,"sha256":"`+archiveTestDigest,
			`"disk":{"size":68719476736,"sha256":"sha256:abc`, 1), false},
		{"hash prefix", strings.ReplaceAll(archiveTestManifest, "sha256:", "SHA256:"), false},
		{"nonhex hash", strings.ReplaceAll(archiveTestManifest, "ba7816", "zz7816"), false},
		{"unknown", strings.ReplaceAll(archiveTestManifest, `"config":`, `"extra":1,"config":`), false},
		{"nested unknown", strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"extra":1,"size":1,`), false},
		{"duplicate", strings.ReplaceAll(archiveTestManifest, `"version":1`, `"version":1,"version":1`), false},
		{"nested duplicate", strings.ReplaceAll(archiveTestManifest, `"size":1,`, `"size":1,"size":1,`), false},
		{"null input", archiveTestNull, false},
		{"missing records", `{"version":1,"boot_abi":1,"arch":"arm64"}`, false},
		{"null config", strings.ReplaceAll(
			archiveTestManifest, `{"size":1,"sha256":"`+archiveTestDigest+`"}`, archiveTestNull), false},
		{"null disk", strings.ReplaceAll(archiveTestManifest,
			`"disk":{"size":68719476736,"sha256":"`+archiveTestDigest+`"}`,
			`"disk":null`), false},
		{"trailing", archiveTestManifest + " {}", false},
		{"too large", archiveTestManifest + strings.Repeat(" ", 65536), false},
		{"limit", archiveTestManifest + strings.Repeat(" ", 65536-len(archiveTestManifest)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeManifest([]byte(tc.data), archiveTestARM64)
			if (err == nil) != tc.valid {
				t.Fatalf("decodeManifest() = %+v, %v; valid = %v", got, err, tc.valid)
			}

			wantConfigSize, wantDiskSize := int64(1), int64(68719476736)
			if tc.name == "maximum sizes" {
				wantConfigSize, wantDiskSize = 1048576, 1099511627776
			}

			if tc.valid && (got.Version != 1 || got.BootABI != 1 || got.Arch != archiveTestARM64 ||
				got.Config.Size != wantConfigSize || got.Disk.Size != wantDiskSize ||
				got.Config.SHA256 != archiveTestDigest || got.Disk.SHA256 != archiveTestDigest) {
				t.Fatalf("manifest = %+v", got)
			}
		})
	}
}

func TestArchiveManifestArchitecture(t *testing.T) {
	t.Parallel()

	for _, arch := range []string{archiveTestAMD64, archiveTestRISCV64} {
		t.Run(arch, func(t *testing.T) {
			t.Parallel()

			data := strings.ReplaceAll(archiveTestManifest, archiveTestARM64, arch)

			manifest, err := decodeManifest([]byte(data), arch)
			if (err == nil) != (arch == archiveTestAMD64) {
				t.Fatalf("architecture %s: %v", arch, err)
			}

			if err == nil && manifest.Arch != arch {
				t.Fatalf("architecture = %s", manifest.Arch)
			}
		})
	}
}

func TestArchiveConfigStrict(t *testing.T) {
	t.Parallel()

	config := vm.DefaultConfig(vm.Image{Ref: "example/image", Digest: archiveTestDigest}, archiveTestARM64)

	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}

	valid := string(data)
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"valid", valid, true},
		{"maximum disk", strings.ReplaceAll(valid, `"disk_gib":64`, `"disk_gib":1024`), true},
		{"large disk", strings.ReplaceAll(valid, `"disk_gib":64`, `"disk_gib":1025`), false},
		{"unknown", strings.ReplaceAll(valid, `"version":1`, `"unknown":1,"version":1`), false},
		{"duplicate", strings.ReplaceAll(valid, `"version":1`, `"version":1,"version":1`), false},
		{"trailing", valid + " {}", false},
		{"null input", archiveTestNull, false},
		{"missing", "{}", false},
		{"arch", strings.ReplaceAll(valid, archiveTestARM64, archiveTestAMD64), false},
		{"egress", strings.ReplaceAll(valid, "hostnames", "invalid"), false},
		{"DNS", strings.ReplaceAll(valid, `"mode":"auto"`, `"mode":"invalid"`), false},
		{"port", strings.ReplaceAll(valid, `"ports":[]`, `"ports":[{"host_port":0,"guest_port":80}]`), false},
		{"credential", strings.ReplaceAll(
			valid, `"credentials":[]`, `"credentials":[{"host":"","secret":"missing"}]`), false},
		{"nested unknown", strings.ReplaceAll(valid, `"mode":"auto"`, `"mode":"auto","unknown":true`), false},
		{"nested duplicate", strings.ReplaceAll(valid, `"mode":"auto"`, `"mode":"auto","mode":"auto"`), false},
		{"limit", valid + strings.Repeat(" ", (1<<20)-len(valid)), true},
		{"too large", valid + strings.Repeat(" ", 1<<20), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeArchiveConfig([]byte(tc.data), archiveTestARM64)
			if (err == nil) != tc.valid {
				t.Fatalf("decodeArchiveConfig() = %+v, %v; valid = %v", got, err, tc.valid)
			}

			want := config
			if tc.name == "maximum disk" {
				want.DiskGiB = 1024
			}

			if tc.valid && (got.Version != 1 || got.Arch != archiveTestARM64 || got.DiskGiB != want.DiskGiB ||
				got.CPUs != 2 || got.MemoryMiB != 2048 || got.Image.Ref != "example/image" ||
				got.Image.Digest != archiveTestDigest || got.Autostart || got.Egress.Mode != "hostnames" ||
				got.DNS.Mode != "auto" || len(got.Ports) != 0 || len(got.Credentials) != 0) {
				t.Fatalf("config = %+v", got)
			}
		})
	}
}

func TestArchiveManifestArchitectureError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		arch, host, want string
	}{
		{
			archiveTestARM64, archiveTestAMD64,
			`archive architecture "arm64" is not compatible with host architecture "amd64"`,
		},
		{
			archiveTestRISCV64, archiveTestRISCV64,
			`archive architecture "riscv64" is not compatible with host architecture "riscv64"`,
		},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			t.Parallel()

			data := strings.ReplaceAll(archiveTestManifest, archiveTestARM64, tc.arch)

			_, err := decodeManifest([]byte(data), tc.host)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("architecture error = %v, want %s", err, tc.want)
			}
		})
	}
}
