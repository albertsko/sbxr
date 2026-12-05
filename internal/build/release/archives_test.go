//nolint:goconst // Keep fixture fields and negative-case names literal and independent of implementation constants.
package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type archiveFixture struct {
	root      string
	dist      string
	payloads  map[string][]byte
	modes     map[string]int64
	types     map[string]byte
	extra     []string
	artifacts []map[string]string
}

func TestReleaseCommands(t *testing.T) { //nolint:paralleltest // Archive fixtures change cwd and environment.
	executable := filepath.Join(t.TempDir(), "sbxr-build")

	build := exec.CommandContext(t.Context(), "go", "build", "-o", executable, "../../../cmd/sbxr-build")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, output)
	}

	f := newArchiveFixture(t)
	f.write(t)
	command := exec.CommandContext(t.Context(), executable, "release-check-archives", f.dist, "1.2.3")

	var stderr bytes.Buffer

	command.Stderr = &stderr

	output, err := command.Output()
	if err != nil || stderr.Len() != 0 {
		t.Fatalf("archive command: %v: %s", err, stderr.String())
	}

	var digests map[string]string
	if err := json.Unmarshal(output, &digests); err != nil {
		t.Fatal(err)
	}

	if len(digests) != 3 {
		t.Fatalf("archive output: %s", output)
	}

	for _, name := range []string{
		"sbxr_1.2.3_darwin_arm64.tar.gz", "sbxr_1.2.3_linux_amd64.tar.gz", "sbxr_1.2.3_linux_arm64.tar.gz",
	} {
		digest, ok := digests[name]
		if !ok {
			t.Fatalf("missing output key %s: %s", name, output)
		}

		if got := fixtureDigest(readFixture(t, filepath.Join(f.dist, name))); got != digest {
			t.Fatalf("digest %s = %s, want %s", name, digest, got)
		}
	}

	dir := t.TempDir()
	candidateFixture(t, dir, "1.2.3")
	command = exec.CommandContext(t.Context(), executable, "release-check-candidate", dir)

	output, err = command.CombinedOutput()
	if err != nil || len(output) != 0 {
		t.Fatalf("candidate command: %v: %s", err, output)
	}
}

func TestRuntimeDynamicTable(t *testing.T) {
	for _, mutation := range []string{
		"needed", "rpath", "runpath", "soname", "strtab", "strings", "mapped", "truncated",
		"string-offset", "unterminated", "oversized",
		"dynamic-offset", "dynamic-unmapped", "dynamic-ambiguous", "strings-ambiguous", "strings-oversized",
	} {
		t.Run(mutation, func(t *testing.T) {
			t.Setenv("LIBKRUN_GLIBC_FLOOR", "2.39")

			data := elfFixture("amd64", true, "")
			offset := binary.LittleEndian.Uint64(data[128:])
			size := binary.LittleEndian.Uint64(data[152:])

			runtime := bytes.Clone(data[offset : offset+size])

			var stringsOffset uint64

			for i := 0; i < len(runtime); i += 16 {
				tag := binary.LittleEndian.Uint64(runtime[i:])
				if mutation == "needed" && tag == 1 {
					binary.LittleEndian.PutUint64(runtime[i+8:], 42)
				}

				if mutation == "soname" && tag == 14 {
					binary.LittleEndian.PutUint64(runtime[i+8:], 42)
				}

				if mutation == "strtab" && tag == 5 {
					binary.LittleEndian.PutUint64(runtime[i+8:], ^uint64(0))
				}

				if mutation == "string-offset" && tag == 1 {
					binary.LittleEndian.PutUint64(runtime[i+8:], ^uint64(0))
				}

				if mutation == "strings-oversized" && tag == 10 {
					binary.LittleEndian.PutUint64(runtime[i+8:], (1<<20)+1)
				}

				if mutation == "mapped" && tag == 5 {
					address := binary.LittleEndian.Uint64(runtime[i+8:])
					binary.LittleEndian.PutUint64(runtime[i+8:], address+0x10000)
				}

				if mutation == "strings" && tag == 5 {
					stringsOffset = binary.LittleEndian.Uint64(runtime[i+8:])
					binary.LittleEndian.PutUint64(runtime[i+8:], uint64(len(data)+len(runtime)))
				}
			}

			if mutation == "rpath" || mutation == "runpath" {
				tag := uint64(15)
				if mutation == "runpath" {
					tag = 29
				}

				runtime = append(binary.LittleEndian.AppendUint64(
					binary.LittleEndian.AppendUint64(nil, tag), 1), runtime...)
			}

			binary.LittleEndian.PutUint64(data[128:], uint64(len(data)))
			binary.LittleEndian.PutUint64(data[136:], uint64(len(data)))
			binary.LittleEndian.PutUint64(data[152:], uint64(len(runtime)))

			data = append(data, runtime...)
			if mutation == "strings" {
				table := bytes.Clone(data[stringsOffset : stringsOffset+50])
				copy(table[1:], "evil.so.6")
				data = append(data, table...)
				binary.LittleEndian.PutUint64(data[208:], uint64(len(data)))
				binary.LittleEndian.PutUint64(data[216:], uint64(len(data)))
			}

			if mutation == "mapped" {
				binary.LittleEndian.PutUint64(data[192:], 0x10000)
				address := binary.LittleEndian.Uint64(data[136:])
				binary.LittleEndian.PutUint64(data[136:], address+0x10000)
			}

			binary.LittleEndian.PutUint64(data[208:], uint64(len(data)))
			binary.LittleEndian.PutUint64(data[216:], uint64(len(data)))

			if mutation == "dynamic-offset" {
				binary.LittleEndian.PutUint64(data[136:], offset)
			}

			if mutation == "dynamic-unmapped" {
				binary.LittleEndian.PutUint64(data[136:], ^uint64(0))
			}

			if mutation == "dynamic-ambiguous" || mutation == "strings-ambiguous" {
				copy(data[64:120], data[176:232])

				if mutation == "strings-ambiguous" {
					binary.LittleEndian.PutUint64(data[96:], offset) // Cover strings but not relocated dynamic bytes.
				}
			}

			if mutation == "unterminated" {
				binary.LittleEndian.PutUint64(data[len(data)-16:], 1)
			}

			if mutation == "oversized" {
				binary.LittleEndian.PutUint64(data[152:], 1<<30)
			}

			if mutation == "truncated" {
				data = data[:len(data)-1]
			}

			path := filepath.Join(t.TempDir(), "lib")
			writeFixture(t, path, data)

			field := map[string]string{
				"needed": "NEEDED", "soname": "SONAME", "rpath": "RPATH", "runpath": "RPATH",
				"strtab": "string table", "truncated": "dynamic",
				"strings": "NEEDED", "mapped": "", "string-offset": "string table offset",
				"unterminated": "unterminated runtime dynamic", "oversized": "segment size",
				"dynamic-offset": "dynamic mapping", "dynamic-unmapped": "dynamic mapping",
				"dynamic-ambiguous": "dynamic mapping", "strings-ambiguous": "string table mapping",
				"strings-oversized": "string table size",
			}[mutation]
			checkResult(t, inspectLinux(path, "amd64", true), field)
		})
	}
}

func addPartialLoadOverlap(data []byte, address, size uint64, atStart bool) {
	start := address + size - 1
	if atStart {
		start = address
	}

	copy(data[64:120], data[176:232]) // Replace the unused library interpreter header with another load segment.
	binary.LittleEndian.PutUint64(data[72:], 0)
	binary.LittleEndian.PutUint64(data[80:], start)
	binary.LittleEndian.PutUint64(data[96:], 1) // Overlap one boundary byte without touching an adjacent table.
	binary.LittleEndian.PutUint64(data[104:], 1)
}

func TestPartialLoadOverlap(t *testing.T) {
	for _, table := range []string{"dynamic", "string"} {
		for _, side := range []string{"start", "end"} {
			t.Run(table+"-"+side, func(t *testing.T) {
				t.Setenv("LIBKRUN_GLIBC_FLOOR", "2.39")

				data := elfFixture("amd64", true, "")
				offset := binary.LittleEndian.Uint64(data[128:])
				size := binary.LittleEndian.Uint64(data[152:])
				address := binary.LittleEndian.Uint64(data[136:])
				field := "runtime dynamic mapping"

				if table == "string" {
					dynamic := data[offset : offset+size]
					for i := 0; i < len(dynamic); i += 16 {
						switch binary.LittleEndian.Uint64(dynamic[i:]) {
						case 5:
							address = binary.LittleEndian.Uint64(dynamic[i+8:])
						case 10:
							size = binary.LittleEndian.Uint64(dynamic[i+8:])
						}
					}

					field = "runtime string table mapping"
				}

				addPartialLoadOverlap(data, address, size, side == "start")

				path := filepath.Join(t.TempDir(), "lib")
				writeFixture(t, path, data)
				checkResult(t, inspectLinux(path, "amd64", true), field)
			})
		}
	}
}

func TestLoadRangeFileOffset(t *testing.T) {
	t.Parallel()

	data := elfFixture("amd64", true, "")
	binary.LittleEndian.PutUint64(data[184:], (^uint64(0)>>1)-7)

	file, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = mappedRange(file, 8, 16)
	checkResult(t, err, "file range")
}

func TestRepeatedRuntimeReferences(t *testing.T) {
	t.Setenv("LIBKRUN_GLIBC_FLOOR", "2.39")

	data := elfFixture("amd64", true, "")
	offset := binary.LittleEndian.Uint64(data[128:])
	size := binary.LittleEndian.Uint64(data[152:])

	dynamic := bytes.Clone(data[offset : offset+size-16])
	for range 256 {
		dynamic = binary.LittleEndian.AppendUint64(dynamic, 1)
		dynamic = binary.LittleEndian.AppendUint64(dynamic, 1)
	}

	dynamic = append(dynamic, make([]byte, 16)...)
	table := make([]byte, 64<<10)
	copy(table, "\x00libc.so.6\x00libkrun.so.1\x00")

	for i := 0; i < len(dynamic); i += 16 {
		switch binary.LittleEndian.Uint64(dynamic[i:]) {
		case 5:
			binary.LittleEndian.PutUint64(dynamic[i+8:], uint64(len(data)+len(dynamic)))
		case 10:
			binary.LittleEndian.PutUint64(dynamic[i+8:], uint64(len(table)))
		}
	}

	binary.LittleEndian.PutUint64(data[128:], uint64(len(data)))
	binary.LittleEndian.PutUint64(data[136:], uint64(len(data)))
	binary.LittleEndian.PutUint64(data[152:], uint64(len(dynamic)))
	data = append(data, dynamic...)
	data = append(data, table...)
	binary.LittleEndian.PutUint64(data[208:], uint64(len(data)))
	binary.LittleEndian.PutUint64(data[216:], uint64(len(data)))

	path := filepath.Join(t.TempDir(), "lib")
	writeFixture(t, path, data)

	result := testing.Benchmark(func(b *testing.B) {
		b.Helper()

		for b.Loop() {
			if err := inspectLinux(path, "amd64", true); err != nil {
				b.Fatal(err)
			}
		}
	})
	if result.N == 0 {
		t.Fatal("repeated-reference validation failed")
	}

	if result.AllocedBytesPerOp() > 2<<20 {
		t.Fatalf("repeated references allocated %d bytes, budget 2 MiB", result.AllocedBytesPerOp())
	}
}

func TestCheckedArchiveDigests(t *testing.T) { //nolint:paralleltest // Uses staged archive cwd and environment.
	f := newArchiveFixture(t)
	f.write(t)

	digests, err := CheckArchiveDigests(f.dist, "1.2.3")
	if err != nil {
		t.Fatal(err)
	}

	if len(digests) != 3 {
		t.Fatalf("checked digests = %v", digests)
	}

	for name, digest := range digests {
		path := filepath.Join(f.dist, name)
		want := fixtureDigest(readFixture(t, path))
		writeFixture(t, path, []byte("replaced after validation"))

		if digest != want || digests[name] != want {
			t.Fatalf("returned digest did not certify checked bytes: %s", name)
		}
	}
}

func elfFixture(arch string, library bool, mutation string) []byte {
	machine := uint16(62)
	loader := "/lib64/ld-linux-x86-64.so.2"

	if arch == "arm64" {
		machine = 183
		loader = "/lib/ld-linux-aarch64.so.1"
	}

	if mutation == "loader" {
		loader = "/wrong"
	}

	strtab := []byte("\x00libc.so.6\x00libkrun.so.1\x00GLIBC_2.39\x00symbol\x00evil.so\x00")
	if mutation == "glibc" {
		strtab = bytes.ReplaceAll(strtab, []byte("GLIBC_2.39"), []byte("GLIBC_2.40"))
	}

	var dynamic []byte

	addDynamic := func(tag, value uint64) {
		dynamic = binary.LittleEndian.AppendUint64(dynamic, tag)
		dynamic = binary.LittleEndian.AppendUint64(dynamic, value)
	}
	if mutation != "no-libc" {
		addDynamic(1, 1)
	}

	if mutation == "needed" {
		addDynamic(1, 42)
	}

	if library && mutation != "soname" {
		addDynamic(14, 11)
	}

	if mutation == "rpath" {
		addDynamic(15, 1)
	}

	if mutation == "runpath" {
		addDynamic(29, 1)
	}

	addDynamic(5, uint64(232+len(loader)+1))
	addDynamic(10, uint64(len(strtab)))
	addDynamic(0x6ffffff0, 0)
	addDynamic(0x6ffffffe, 0)
	addDynamic(0x6fffffff, 1)
	addDynamic(0, 0)

	symbols := make([]byte, 48)
	binary.LittleEndian.PutUint32(symbols[24:], 35)
	symbols[28] = 0x12
	versions := []byte{0, 0, 2, 0}
	needs := make([]byte, 32)
	binary.LittleEndian.PutUint16(needs, 1)
	binary.LittleEndian.PutUint16(needs[2:], 1)
	binary.LittleEndian.PutUint32(needs[4:], 1)
	binary.LittleEndian.PutUint32(needs[8:], 16)
	binary.LittleEndian.PutUint16(needs[22:], 2)
	binary.LittleEndian.PutUint32(needs[24:], 24)

	if mutation == "no-versions" {
		versions = []byte{0, 0, 0, 0}
	}

	type section struct {
		name string
		kind uint32
		link uint32
		size uint64
		data []byte
	}

	sections := []section{
		{"", 0, 0, 0, nil},
		{".dynstr", 3, 0, 0, strtab},
		{".dynamic", 6, 1, 16, dynamic},
		{".dynsym", 11, 1, 24, symbols},
		{".gnu.version", 0x6fffffff, 3, 2, versions},
		{".gnu.version_r", 0x6ffffffe, 1, 0, needs},
		{".shstrtab", 3, 0, 0, nil},
	}

	var names []byte

	nameOffsets := make([]uint32, len(sections))
	for i, section := range sections {
		nameOffsets[i] = uint32(len(names))
		names = append(names, []byte(section.name)...)
		names = append(names, 0)
	}

	sections[6].data = names

	var headers [232]byte

	data := headers[:]
	copy(data, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1})
	binary.LittleEndian.PutUint16(data[16:], 3)
	binary.LittleEndian.PutUint16(data[18:], machine)
	binary.LittleEndian.PutUint32(data[20:], 1)
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[52:], 64)
	binary.LittleEndian.PutUint16(data[54:], 56)
	binary.LittleEndian.PutUint16(data[56:], 3)
	binary.LittleEndian.PutUint16(data[58:], 64)
	binary.LittleEndian.PutUint16(data[60:], uint16(len(sections)))
	binary.LittleEndian.PutUint16(data[62:], 6)
	binary.LittleEndian.PutUint32(data[64:], 3)
	binary.LittleEndian.PutUint64(data[72:], 232)
	binary.LittleEndian.PutUint64(data[96:], uint64(len(loader)+1))
	data = append(data, []byte(loader)...)
	data = append(data, 0)

	offsets := make([]uint64, len(sections))
	for i, section := range sections {
		offsets[i] = uint64(len(data))
		data = append(data, section.data...)
	}

	binary.LittleEndian.PutUint32(data[120:], 2)
	binary.LittleEndian.PutUint64(data[128:], offsets[2])
	binary.LittleEndian.PutUint64(data[136:], offsets[2])
	binary.LittleEndian.PutUint64(data[152:], uint64(len(dynamic)))

	for offset := 0; offset < len(dynamic); offset += 16 {
		tag := binary.LittleEndian.Uint64(dynamic[offset:])
		if tag == 0x6ffffff0 {
			binary.LittleEndian.PutUint64(data[int(offsets[2])+offset+8:], offsets[4])
		}

		if tag == 0x6ffffffe {
			binary.LittleEndian.PutUint64(data[int(offsets[2])+offset+8:], offsets[5])
		}
	}

	binary.LittleEndian.PutUint64(data[40:], uint64(len(data)))

	for i, section := range sections {
		header := make([]byte, 64)
		binary.LittleEndian.PutUint32(header, nameOffsets[i])
		binary.LittleEndian.PutUint32(header[4:], section.kind)

		if i > 0 && i < 6 {
			binary.LittleEndian.PutUint64(header[8:], 2)
		}

		binary.LittleEndian.PutUint64(header[16:], offsets[i])
		binary.LittleEndian.PutUint64(header[24:], offsets[i])
		binary.LittleEndian.PutUint64(header[32:], uint64(len(section.data)))
		binary.LittleEndian.PutUint32(header[40:], section.link)

		if i == 3 || i == 5 {
			binary.LittleEndian.PutUint32(header[44:], 1)
		}

		binary.LittleEndian.PutUint64(header[56:], section.size)
		data = append(data, header...)
	}

	binary.LittleEndian.PutUint32(data[176:], 1)
	binary.LittleEndian.PutUint64(data[208:], uint64(len(data)))
	binary.LittleEndian.PutUint64(data[216:], uint64(len(data)))

	return data
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)

	for key, value := range map[string]string{
		"KERNEL_VERSION": "6.18", "KERNEL_REVISION": "sbxr.2", "KERNEL_RELEASE_TAG": "guest-kernel-test",
		"KERNEL_ARCHIVE_SHA256_ARM64": "arm-archive", "KERNEL_ARCHIVE_SHA256_AMD64": "amd-archive",
		"KERNEL_SOURCE_SHA256": "source", "KERNEL_SOURCE_ARCHIVE_SHA256": "source-archive",
		"UBUNTU_IMAGE": "ubuntu", "UBUNTU_SNAPSHOT": "snapshot", "LIBKRUN_GLIBC_FLOOR": "2.39",
	} {
		t.Setenv(key, value)
	}

	f := &archiveFixture{
		root: root, dist: filepath.Join(root, "dist"), payloads: map[string][]byte{},
		modes: map[string]int64{}, types: map[string]byte{},
	}

	for _, target := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
		system, arch, _ := strings.Cut(target, "-")
		darwin := system == "darwin"
		library := "libkrun.so.1"
		main := elfFixture(arch, false, "")
		lib := elfFixture(arch, true, "")

		if darwin {
			library = "libkrun.1.dylib"
			main = make([]byte, 64)
			copy(main, []byte{0xcf, 0xfa, 0xed, 0xfe, 0x0c, 0, 0, 1})
			lib = bytes.Clone(main)
			lib[12] = 8
			f.payloads[target+"/libexec/sbxr/sbxr-keychain-helper"] = main
			t.Setenv("SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64", fixtureDigest(main))
		}

		kernel := make([]byte, 64)
		format := "raw"

		if arch == "arm64" {
			copy(kernel[56:], "ARM\x64")
		} else {
			copy(kernel, "\x7fELF")
			kernel[18] = 62
			format = "elf"
		}

		rootfs := make([]byte, 1082)
		copy(rootfs[1080:], "\x53\xef")

		sourceURL := "https://github.com/albertsko/sbxr/releases/download/guest-kernel-test/" +
			"sbxr-kernel-v6.18-sbxr.2-source.tar.gz"
		manifest := map[string]string{
			"arch": arch, "kernel_format": format, "kernel_payload_sha256": fixtureDigest(kernel),
			"kernel_release": "6.18-sbxr.2", "kernel_version": "6.18", "kernel_revision": "sbxr.2",
			"kernel_archive_sha256": os.Getenv("KERNEL_ARCHIVE_SHA256_" + strings.ToUpper(arch)),
			"kernel_source_sha256":  "source", "kernel_source_archive_url": sourceURL,
			"kernel_source_archive_sha256": "source-archive", "kernel_config_sha256": strings.Repeat("a", 64),
			"ubuntu_image": "ubuntu", "ubuntu_snapshot": "snapshot", "rootfs_tar_sha256": strings.Repeat("b", 64),
			"rootfs_oci_digest": "sha256:" + strings.Repeat("c", 64),
		}

		manifestJSON, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}

		for name, data := range map[string][]byte{
			"kernel": kernel, "root.ext4": rootfs, "initramfs.cpio": []byte("070701"),
			"manifest.json": manifestJSON, library: lib,
			"kernel-NOTICE.txt":   []byte("GPL-2.0-only 6.18-sbxr.2 " + sourceURL + " source-archive"),
			"libkrun-LICENSE.txt": []byte("Apache License\nVersion 2.0, January 2004\n"),
		} {
			f.payloads[target+"/libexec/sbxr/"+name] = data
		}

		f.payloads[target+"/bin/sbxr"] = main
		f.artifacts = append(f.artifacts, map[string]string{
			"type": "Binary", "name": "bin/sbxr", "goos": system, "goarch": arch,
			"path": filepath.Join(root, target, "sbxr"),
		})
	}

	return f
}

func (f *archiveFixture) write(t *testing.T) {
	t.Helper()

	archives := make(map[string]string)

	for _, target := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
		var buffer bytes.Buffer

		gz := gzip.NewWriter(&buffer)
		tw := tar.NewWriter(gz)

		var names []string

		for key := range f.payloads {
			if after, ok := strings.CutPrefix(key, target+"/"); ok {
				names = append(names, after)
			}
		}

		names = append(names, "bin", "libexec", "libexec/sbxr")
		if target == "darwin-arm64" {
			names = append(names, f.extra...)
		}

		for _, name := range names {
			key := target + "/" + name
			stagedData := f.payloads[key]
			data := stagedData
			mode := int64(0o644)

			kind := byte(tar.TypeReg)
			if name == "bin" || name == "libexec" || name == "libexec/sbxr" {
				kind = tar.TypeDir
				mode = 0o755
				data = nil
			}

			if name == "bin/sbxr" || name == "libexec/sbxr/libkrun.1.dylib" || name == "libexec/sbxr/libkrun.so.1" ||
				strings.HasSuffix(name, "sbxr-keychain-helper") {
				mode = 0o755
			}

			if custom, ok := f.modes[key]; ok {
				mode = custom
			}

			if custom, ok := f.types[key]; ok {
				kind = custom
			}

			if kind != tar.TypeReg {
				data = nil
			}

			header := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), Typeflag: kind}
			if err := tw.WriteHeader(header); err != nil {
				t.Fatal(err)
			}

			if _, err := tw.Write(data); err != nil {
				t.Fatal(err)
			}

			if kind == tar.TypeDir {
				continue
			}

			staged := filepath.Join(f.root, "bin", "release-payloads", target, name)
			if name == "bin/sbxr" {
				staged = filepath.Join(f.root, target, "sbxr")
			}

			writeFixture(t, staged, stagedData)
		}

		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}

		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}

		name := "sbxr_1.2.3_" + strings.ReplaceAll(target, "-", "_") + ".tar.gz"
		writeArchiveFixture(t, f.dist, name, buffer.Bytes(), archives)
	}

	writeChecksumsFixture(t, f.dist, archives)
	writeJSON(t, filepath.Join(f.dist, "artifacts.json"), f.artifacts)
}

func TestCheckArchives(t *testing.T) {
	tests := []struct{ name, field string }{
		{"valid", ""},
		{"version", "version"},
		{"missing-build", "build"},
		{"duplicate-build", "build"},
		{"extra-archive", "archives"},
		{"checksum", "checksums.txt"},
		{"traversal", "unexpected member"},
		{"absolute", "unexpected member"},
		{"duplicate", "unexpected member"},
		{"symlink", "unexpected member"},
		{"hardlink", "unexpected member"},
		{"device", "unexpected member"},
		{"directory-duplicate", "unexpected member"},
		{"directory-mode", "unsafe directory"},
		{"mode", "mode/size"},
		{"empty", "mode/size"},
		{"missing-member", "missing members"},
		{"missing-libkrun-license", "missing members"},
		{"executable-libkrun-license", "mode/size"},
		{"macho", "Mach-O"},
		{"bundle", "MH_BUNDLE"},
		{"bundle-truncated", "MH_BUNDLE"},
		{"main-truncated", "Mach-O"},
		{"elf-amd64", "ELF target"},
		{"elf-arm64", "ELF target"},
		{"kernel-arm64", "arm64 kernel"},
		{"kernel-amd64", "amd64 kernel"},
		{"ext4", "ext4 header"},
		{"cpio", "cpio header"},
		{"digest", "payload digest"},
		{"staged-symlink", "payload digest"},
		{"helper-pin", "helper pin"},
		{"arch", "image target"},
		{"kernel_format", "image target"},
		{"kernel_payload_sha256", "kernel provenance"},
		{"kernel_release", "kernel provenance"},
		{"kernel_version", "kernel provenance"},
		{"kernel_revision", "kernel provenance"},
		{"kernel_archive_sha256", "kernel provenance"},
		{"kernel_source_sha256", "kernel provenance"},
		{"kernel_source_archive_url", "kernel provenance"},
		{"kernel_source_archive_sha256", "kernel provenance"},
		{"kernel_config_sha256", "kernel provenance"},
		{"notice-license", "source notice"},
		{"notice-release", ""}, // The required URL already contains the release.
		{"notice-url", "source notice"},
		{"notice-sha", "source notice"},
		{"ubuntu_image", "image provenance"},
		{"ubuntu_snapshot", "image provenance"},
		{"rootfs_tar_sha256", "image provenance"},
		{"rootfs_oci_digest", "image provenance"},
		{"main-loader", "loader"},
		{"main-rpath", "RPATH"},
		{"main-runpath", "RPATH"},
		{"main-needed", "NEEDED"},
		{"main-no-libc", "NEEDED"},
		{"main-glibc", "glibc floor"},
		{"lib-soname", "SONAME"},
		{"lib-rpath", "RPATH"},
		{"lib-runpath", "RPATH"},
		{"lib-needed", "NEEDED"},
		{"lib-no-libc", "NEEDED"},
		{"lib-glibc", "glibc floor"},
		{"lib-no-versions", "glibc floor"},
		{"main-no-versions", ""},
		{"artifact-extra-fields", ""},
		{"artifact-nonmatching-platform", ""},
		{"artifact-missing-type", "type"},
		{"archive-missing", "archive"},
		{"archive-corrupt", "archive"},
		{"staged-missing", "payload digest"},
		{"manifest-invalid-json", "manifest.json"},
		{"notice-invalid-utf8", "kernel-NOTICE.txt"},
		{"missing-env", "UBUNTU_IMAGE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			mutateArchive(t, f, tt.name)

			if tt.name == "kernel-arm64" || tt.name == "kernel-amd64" || tt.name == "empty" {
				target := "darwin-arm64"
				if tt.name == "kernel-amd64" {
					target = "linux-amd64"
				}

				prefix := target + "/libexec/sbxr/"

				key := prefix + "manifest.json"
				f.payloads[key] = mutateManifestFixture(t, f.payloads[key], func(manifest map[string]string) {
					manifest["kernel_payload_sha256"] = fixtureDigest(f.payloads[prefix+"kernel"])
				})
			}

			f.write(t)

			version := "1.2.3"

			switch tt.name {
			case "version":
				version = "v1"
			case "extra-archive":
				writeFixture(t, filepath.Join(f.dist, "extra.tar.gz"), []byte("extra"))
			case "checksum":
				writeFixture(t, filepath.Join(f.dist, "checksums.txt"), []byte("bad"))
			case "digest":
				writeFixture(t, filepath.Join(f.root, "darwin-arm64", "sbxr"), []byte("different"))
			case "staged-symlink":
				path := filepath.Join(f.root, "darwin-arm64", "sbxr")
				if err := os.Rename(path, path+".real"); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(path+".real", path); err != nil {
					t.Fatal(err)
				}
			case "helper-pin":
				t.Setenv("SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64", "bad")
			case "missing-env":
				if err := os.Unsetenv("UBUNTU_IMAGE"); err != nil {
					t.Fatal(err)
				}
			case "artifact-extra-fields", "artifact-missing-type", "artifact-nonmatching-platform":
				var artifacts []map[string]any
				if err := json.Unmarshal(
					readFixture(t, filepath.Join(f.dist, "artifacts.json")),
					&artifacts,
				); err != nil {
					t.Fatal(err)
				}

				artifacts[0]["extra"] = map[string]any{"ID": "sbxr", "Replaces": nil}

				artifacts[0]["size"] = 100
				if tt.name == "artifact-nonmatching-platform" {
					artifacts = append(artifacts, map[string]any{
						"type": "Binary", "name": "bin/sbxr", "goos": 123, "goarch": nil, "path": false,
					})
				}

				if tt.name == "artifact-missing-type" {
					delete(artifacts[0], "type")
				}

				writeJSON(t, filepath.Join(f.dist, "artifacts.json"), artifacts)
			case "archive-missing", "staged-missing":
				path := filepath.Join(f.dist, "sbxr_1.2.3_darwin_arm64.tar.gz")
				if tt.name == "staged-missing" {
					path = filepath.Join(f.root, "darwin-arm64", "sbxr")
				}

				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "archive-corrupt":
				writeFixture(t, filepath.Join(f.dist, "sbxr_1.2.3_darwin_arm64.tar.gz"), []byte("bad"))
			}

			checkResult(t, CheckArchives(f.dist, version), tt.field)
		})
	}
}

func mutateArchive(t *testing.T, f *archiveFixture, name string) {
	t.Helper()

	prefix := "darwin-arm64/libexec/sbxr/"

	switch name {
	case "missing-build":
		f.artifacts = f.artifacts[1:]
	case "duplicate-build":
		f.artifacts = append(f.artifacts, f.artifacts[0])
	case "traversal", "absolute", "duplicate", "directory-duplicate":
		f.extra = []string{map[string]string{
			"traversal": "../escape", "absolute": "/escape", "duplicate": "bin/sbxr", "directory-duplicate": "bin",
		}[name]}
	case "symlink", "hardlink", "device":
		f.types[prefix+"kernel"] = map[string]byte{
			"symlink": tar.TypeSymlink, "hardlink": tar.TypeLink, "device": tar.TypeChar,
		}[name]
	case "directory-mode":
		f.modes["darwin-arm64/bin"] = 0o777
	case "mode":
		f.modes[prefix+"kernel"] = 0o755
	case "empty":
		f.payloads[prefix+"kernel"] = nil
	case "missing-member":
		delete(f.payloads, prefix+"root.ext4")
	case "missing-libkrun-license":
		delete(f.payloads, prefix+"libkrun-LICENSE.txt")
	case "executable-libkrun-license":
		f.modes[prefix+"libkrun-LICENSE.txt"] = 0o755
	case "macho":
		f.payloads["darwin-arm64/bin/sbxr"][0] = 0
	case "bundle":
		f.payloads[prefix+"libkrun.1.dylib"][12] = 2
	case "bundle-truncated":
		f.payloads[prefix+"libkrun.1.dylib"] = f.payloads[prefix+"libkrun.1.dylib"][:13]
	case "main-truncated":
		f.payloads["darwin-arm64/bin/sbxr"] = f.payloads["darwin-arm64/bin/sbxr"][:8]
	case "elf-amd64", "elf-arm64":
		arch := strings.TrimPrefix(name, "elf-")
		f.payloads["linux-"+arch+"/libexec/sbxr/libkrun.so.1"][18] = 0
	case "kernel-arm64":
		f.payloads[prefix+"kernel"][56] = 0
	case "kernel-amd64":
		f.payloads["linux-amd64/libexec/sbxr/kernel"][18] = 0
	case "ext4":
		f.payloads[prefix+"root.ext4"][1080] = 0
	case "cpio":
		f.payloads[prefix+"initramfs.cpio"][0] = 0
	case "manifest-invalid-json":
		f.payloads[prefix+"manifest.json"] = []byte("{")
	case "notice-invalid-utf8":
		f.payloads[prefix+"kernel-NOTICE.txt"] = append(f.payloads[prefix+"kernel-NOTICE.txt"], 0xff)
	case "missing-env":
		for key, data := range f.payloads {
			if strings.HasSuffix(key, "/manifest.json") {
				f.payloads[key] = bytes.ReplaceAll(data, []byte(`"ubuntu_image":"ubuntu"`), []byte(`"ubuntu_image":""`))
			}
		}
	case "notice-release":
		f.payloads[prefix+"kernel-NOTICE.txt"] = bytes.Replace(
			f.payloads[prefix+"kernel-NOTICE.txt"], []byte("6.18-sbxr.2 "), nil, 1)
	case "notice-license", "notice-url", "notice-sha":
		text := map[string]string{
			"notice-license": "GPL-2.0-only",
			"notice-url":     "https://", "notice-sha": "source-archive",
		}[name]
		f.payloads[prefix+"kernel-NOTICE.txt"] = bytes.ReplaceAll(
			f.payloads[prefix+"kernel-NOTICE.txt"], []byte(text), []byte("wrong"))
	default:
		if strings.HasPrefix(name, "main-") || strings.HasPrefix(name, "lib-") {
			library := strings.HasPrefix(name, "lib-")
			_, mutation, _ := strings.Cut(name, "-")

			path := "linux-amd64/bin/sbxr"
			if library {
				path = "linux-amd64/libexec/sbxr/libkrun.so.1"
			}

			f.payloads[path] = elfFixture("amd64", library, mutation)

			return
		}

		key := prefix + "manifest.json"
		f.payloads[key] = mutateManifestFixture(t, f.payloads[key], func(manifest map[string]string) {
			if _, ok := manifest[name]; ok {
				manifest[name] = "wrong"
			}
		})
	}
}
