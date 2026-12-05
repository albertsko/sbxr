package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	mainMember = "bin/sbxr"
	archARM64  = "arm64"
	archAMD64  = "amd64"
	libcName   = "libc.so.6"
)

var (
	shaPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ociPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	glibcPattern = regexp.MustCompile(`^GLIBC_(\d+(?:\.\d+)+)`)
)

// CheckArchives validates the GoReleaser outputs against their staged payloads.
func CheckArchives(dist, version string) error {
	_, err := CheckArchiveDigests(dist, version)
	return err
}

// CheckArchiveDigests returns the digest map verified against checksums.txt.
func CheckArchiveDigests(dist, version string) (map[string]string, error) {
	if !versionPattern.MatchString(version) {
		return nil, fmt.Errorf("invalid version")
	}

	var artifacts []map[string]any
	if err := readJSON(filepath.Join(dist, "artifacts.json"), &artifacts); err != nil {
		return nil, err
	}

	archives := make(map[string]string)

	for i, target := range []string{"darwin-arm64", "linux-amd64", "linux-arm64"} {
		binary, err := artifactBinary(artifacts, target)
		if err != nil {
			return nil, err
		}

		name := archiveNames(version)[i]

		path := filepath.Join(dist, name)
		if err := checkArchive(path, target, binary); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		digest, err := fileDigest(path)
		if err != nil {
			return nil, err
		}

		archives[name] = digest
	}

	if err := checkChecksums(dist, archives); err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(dist)
	if err != nil {
		return nil, fmt.Errorf("read dist: %w", err)
	}

	for _, entry := range entries {
		if _, ok := archives[entry.Name()]; !ok && strings.HasSuffix(entry.Name(), ".tar.gz") {
			return nil, fmt.Errorf("unexpected archives: %s", entry.Name())
		}
	}

	return archives, nil
}

func artifactBinary(artifacts []map[string]any, target string) (string, error) {
	var binaries []string

	for _, artifact := range artifacts {
		if _, ok := artifact["type"]; !ok {
			return "", fmt.Errorf("artifact missing type")
		}

		if artifact["type"] != "Binary" {
			continue
		}

		if _, ok := artifact["name"]; !ok {
			return "", fmt.Errorf("artifact missing name")
		}

		if artifact["name"] != mainMember {
			continue
		}

		goos, osOK := artifact["goos"]

		goarch, archOK := artifact["goarch"]
		if !osOK || !archOK {
			return "", fmt.Errorf("artifact goos/goarch")
		}

		system, arch, _ := strings.Cut(target, "-")
		if goos != system || goarch != arch {
			continue
		}

		path, ok := artifact["path"].(string)
		if !ok {
			return "", fmt.Errorf("artifact path")
		}

		binaries = append(binaries, path)
	}

	if len(binaries) != 1 {
		return "", fmt.Errorf("missing or duplicate build: %s", target)
	}

	return binaries[0], nil
}

func checkArchive(path, target, binary string) error {
	system, arch, _ := strings.Cut(target, "-")
	darwin := system == "darwin"

	library := "libkrun.so.1"
	if darwin {
		library = "libkrun.1.dylib"
	} else if err := inspectLinux(binary, arch, false); err != nil {
		return err
	}

	members := archiveMembers(library, darwin)

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}

	defer func() { _ = file.Close() }() // Read-only close cannot affect validation.

	compressed, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("gzip archive: %w", err)
	}

	defer func() { _ = compressed.Close() }() // The reader is drained below.

	archive := tar.NewReader(compressed)
	directories := map[string]bool{"bin": true, "libexec": true, "libexec/sbxr": true}

	for {
		member, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}

		name := member.Name
		if member.Typeflag == tar.TypeDir {
			name = strings.TrimRight(name, "/") // Directory headers allow trailing slashes.
		}

		if member.Typeflag == tar.TypeDir && directories[name] && member.Mode&0o7022 != 0 {
			return fmt.Errorf("unsafe directory: %s", name)
		}

		if member.Typeflag == tar.TypeDir && directories[name] {
			delete(directories, name)
			continue
		}

		mode, ok := members[name]
		if !ok || member.Typeflag != tar.TypeReg { // tar.Reader normalizes legacy regular files.
			return fmt.Errorf("unexpected member: %s", name)
		}

		delete(members, name)

		if member.Size <= 0 || member.Mode != mode {
			return fmt.Errorf("mode/size: %s", name)
		}

		stage := filepath.Join("bin", "release-payloads", target, name) //nolint:gosec // Exact member allowlist above.
		if name == mainMember {
			stage = binary
		}

		if err := checkMember(archive, name, stage, arch, library, darwin); err != nil {
			return err
		}
	}

	if len(members) != 0 {
		return fmt.Errorf("missing members: %v", members)
	}

	if _, err := io.Copy(io.Discard, compressed); err != nil { //nolint:gosec // Stream build output, not into memory.
		return fmt.Errorf("read gzip: %w", err)
	}

	return nil
}

func archiveMembers(library string, darwin bool) map[string]int64 {
	members := map[string]int64{mainMember: 0o755}
	for _, name := range []string{
		"kernel", "initramfs.cpio", "root.ext4", "manifest.json", "kernel-NOTICE.txt", "libkrun-LICENSE.txt",
	} {
		members["libexec/sbxr/"+name] = 0o644
	}

	members["libexec/sbxr/"+library] = 0o755
	if darwin {
		members["libexec/sbxr/sbxr-keychain-helper"] = 0o755
	}

	return members
}

func checkMember(stream io.Reader, name, staged, arch, library string, darwin bool) error {
	header, err := io.ReadAll(io.LimitReader(stream, 4096))
	if err != nil {
		return fmt.Errorf("read member %s: %w", name, err)
	}

	if err := checkHeader(header, name, arch, library, darwin); err != nil {
		return err
	}

	hash := sha256.New()

	_, _ = hash.Write(header) // Hash writes never fail.
	if _, err := io.Copy(hash, stream); err != nil {
		return fmt.Errorf("read member %s: %w", name, err)
	}

	digest := fmt.Sprintf("%x", hash.Sum(nil))

	info, err := os.Lstat(staged)
	if err != nil {
		return fmt.Errorf("payload digest: %s: %w", name, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("payload digest: %s is a symlink", name)
	}

	if err := checkDigest(staged, digest); err != nil {
		return fmt.Errorf("payload digest: %s: %w", name, err)
	}

	if strings.HasSuffix(name, "sbxr-keychain-helper") &&
		digest != os.Getenv("SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64") {
		return fmt.Errorf("helper pin")
	}

	if strings.HasSuffix(name, "manifest.json") {
		return checkImageManifest(staged, arch)
	}

	if strings.HasSuffix(name, library) && !darwin {
		return inspectLinux(staged, arch, true)
	}

	return nil
}

func checkHeader(header []byte, name, arch, library string, darwin bool) error {
	has := func(offset int, value string) bool {
		return len(header) >= offset+len(value) && string(header[offset:offset+len(value)]) == value
	}

	if name == mainMember || strings.HasSuffix(name, library) || strings.HasSuffix(name, "sbxr-keychain-helper") {
		if err := checkExecutableHeader(has, name, arch, library, darwin); err != nil {
			return err
		}
	}

	if strings.HasSuffix(name, "/kernel") {
		if arch == archARM64 && !has(56, "ARM\x64") {
			return fmt.Errorf("arm64 kernel header")
		}

		if arch == archAMD64 && (!has(0, "\x7fELF") || !has(18, "\x3e\x00")) {
			return fmt.Errorf("amd64 kernel header")
		}
	}

	if strings.HasSuffix(name, "/root.ext4") && !has(1080, "\x53\xef") {
		return fmt.Errorf("ext4 header")
	}

	if strings.HasSuffix(name, "/initramfs.cpio") && !has(0, "070701") {
		return fmt.Errorf("initramfs cpio header")
	}

	return nil
}

func checkExecutableHeader(has func(int, string) bool, name, arch, library string, darwin bool) error {
	if darwin {
		if !has(0, "\xcf\xfa\xed\xfe\x0c\x00\x00\x01") || (name == mainMember && !has(16, "")) {
			return fmt.Errorf("not Mach-O arm64: %s", name)
		}

		if strings.HasSuffix(name, library) &&
			!has(12, "\x08\x00\x00\x00") { // Deliberately require all 16 header bytes.
			return fmt.Errorf("not MH_BUNDLE: %s", name)
		}

		return nil
	}

	machine := "\x3e\x00"
	if arch == archARM64 {
		machine = "\xb7\x00"
	}

	if !has(0, "\x7fELF\x02\x01") || !has(18, machine) {
		return fmt.Errorf("ELF target: %s", name)
	}

	return nil
}

func checkImageManifest(path, arch string) error {
	for _, variable := range []string{
		"KERNEL_VERSION", "KERNEL_REVISION", "KERNEL_RELEASE_TAG", "KERNEL_ARCHIVE_SHA256_" + strings.ToUpper(arch),
		"KERNEL_SOURCE_SHA256", "KERNEL_SOURCE_ARCHIVE_SHA256", "UBUNTU_IMAGE", "UBUNTU_SNAPSHOT",
	} {
		if _, ok := os.LookupEnv(variable); !ok {
			return fmt.Errorf("missing %s", variable)
		}
	}

	var manifest map[string]any
	if err := readJSON(path, &manifest); err != nil {
		return err
	}

	format := "raw"
	if arch == archAMD64 {
		format = "elf"
	}

	if manifest["arch"] != arch || manifest["kernel_format"] != format {
		return fmt.Errorf("image target")
	}

	kernelDigest, err := fileDigest(filepath.Join(filepath.Dir(path), "kernel"))
	if err != nil {
		return err
	}

	release := os.Getenv("KERNEL_VERSION") + "-" + os.Getenv("KERNEL_REVISION")
	sourceURL := "https://github.com/albertsko/sbxr/releases/download/" + os.Getenv("KERNEL_RELEASE_TAG") +
		"/sbxr-kernel-v" + release + "-source.tar.gz"

	expected := map[string]string{
		"kernel_payload_sha256":        kernelDigest,
		"kernel_release":               release,
		"kernel_version":               os.Getenv("KERNEL_VERSION"),
		"kernel_revision":              os.Getenv("KERNEL_REVISION"),
		"kernel_archive_sha256":        os.Getenv("KERNEL_ARCHIVE_SHA256_" + strings.ToUpper(arch)),
		"kernel_source_sha256":         os.Getenv("KERNEL_SOURCE_SHA256"),
		"kernel_source_archive_url":    sourceURL,
		"kernel_source_archive_sha256": os.Getenv("KERNEL_SOURCE_ARCHIVE_SHA256"),
	}
	for key, value := range expected {
		if manifest[key] != value {
			return fmt.Errorf("kernel provenance: %s", key)
		}
	}

	config, _ := manifest["kernel_config_sha256"].(string)
	if !shaPattern.MatchString(config) {
		return fmt.Errorf("kernel provenance: kernel_config_sha256")
	}

	notice, err := readText(filepath.Join(filepath.Dir(path), "kernel-NOTICE.txt"))
	if err != nil {
		return err
	}

	for _, text := range []string{"GPL-2.0-only", release, sourceURL, os.Getenv("KERNEL_SOURCE_ARCHIVE_SHA256")} {
		if !strings.Contains(notice, text) {
			return fmt.Errorf("kernel corresponding source notice: %s", text)
		}
	}

	rootfs, _ := manifest["rootfs_tar_sha256"].(string)

	oci, _ := manifest["rootfs_oci_digest"].(string)
	if manifest["ubuntu_image"] != os.Getenv("UBUNTU_IMAGE") ||
		manifest["ubuntu_snapshot"] != os.Getenv("UBUNTU_SNAPSHOT") ||
		!shaPattern.MatchString(rootfs) || !ociPattern.MatchString(oci) {
		return fmt.Errorf("image provenance")
	}

	return nil
}

func inspectLinux(path, arch string, library bool) error {
	file, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("read ELF %s: %w", path, err)
	}
	defer func() { _ = file.Close() }() // Read-only close cannot affect validation.

	dynamic, err := runtimeDynamic(file)
	if err != nil {
		return err
	}

	table, err := runtimeStringTable(file, dynamic)
	if err != nil {
		return err
	}

	if !library {
		if err := checkLoader(file, arch); err != nil {
			return err
		}
	}

	if err := checkRuntimeLibraries(dynamic, table, arch, library); err != nil {
		return err
	}

	return checkGLIBC(file, library)
}

func checkRuntimeLibraries(dynamic map[elf.DynTag][]uint64, table []byte, arch string, library bool) error {
	if library {
		if len(dynamic[elf.DT_SONAME]) != 1 {
			return fmt.Errorf("linux library SONAME count")
		}

		name, err := runtimeName(table, dynamic[elf.DT_SONAME][0])
		if err != nil {
			return err
		}

		if string(name) != "libkrun.so.1" {
			return fmt.Errorf("linux library SONAME: %s", name)
		}
	}

	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		if len(dynamic[tag]) != 0 {
			return fmt.Errorf("linux RPATH or RUNPATH")
		}
	}

	allowed := map[string]bool{libcName: true, "libdl.so.2": true, "libpthread.so.0": true}
	if library {
		allowed = map[string]bool{libcName: true, "libgcc_s.so.1": true}
		if arch == archAMD64 {
			allowed["ld-linux-x86-64.so.2"] = true
		}
	}

	libc := false

	for _, offset := range dynamic[elf.DT_NEEDED] {
		name, err := runtimeName(table, offset)
		if err != nil {
			return err
		}

		if !allowed[string(name)] {
			return fmt.Errorf("linux NEEDED: %s", name)
		}

		libc = libc || string(name) == libcName
	}

	if !libc {
		return fmt.Errorf("linux NEEDED: missing libc.so.6")
	}

	return nil
}

func runtimeDynamic(file *elf.File) (map[elf.DynTag][]uint64, error) {
	if file.Class != elf.ELFCLASS64 {
		return nil, fmt.Errorf("runtime dynamic table requires ELF64")
	}

	var segment *elf.Prog

	for _, program := range file.Progs {
		if program.Type != elf.PT_DYNAMIC {
			continue
		}

		if segment != nil {
			return nil, fmt.Errorf("duplicate runtime dynamic segment")
		}

		segment = program
	}

	if segment == nil || segment.Filesz == 0 || segment.Filesz > 1<<20 || segment.Filesz%16 != 0 {
		return nil, fmt.Errorf("invalid runtime dynamic segment size")
	}

	load, offset, err := mappedRange(file, segment.Vaddr, segment.Filesz)
	if err != nil {
		return nil, fmt.Errorf("runtime dynamic mapping: %w", err)
	}

	if load.Off > math.MaxUint64-offset || load.Off+offset != segment.Off {
		return nil, fmt.Errorf("runtime dynamic mapping disagrees with file offset")
	}

	data := make([]byte, int(segment.Filesz))
	if _, err := load.ReadAt(data, int64(offset)); err != nil { //nolint:gosec // mappedRange bounds offset to MaxInt64.
		return nil, fmt.Errorf("runtime dynamic segment: %w", err)
	}

	dynamic := make(map[elf.DynTag][]uint64)

	for offset := 0; offset < len(data); offset += 16 {
		value := file.ByteOrder.Uint64(data[offset:])
		if value > math.MaxInt {
			return nil, fmt.Errorf("invalid runtime dynamic tag")
		}

		tag := elf.DynTag(value)
		if tag == elf.DT_NULL {
			return dynamic, nil
		}

		dynamic[tag] = append(dynamic[tag], file.ByteOrder.Uint64(data[offset+8:]))
	}

	return nil, fmt.Errorf("unterminated runtime dynamic segment")
}

func runtimeStringTable(file *elf.File, dynamic map[elf.DynTag][]uint64) ([]byte, error) {
	if len(dynamic[elf.DT_STRTAB]) != 1 || len(dynamic[elf.DT_STRSZ]) != 1 {
		return nil, fmt.Errorf("runtime string table address/size")
	}

	base, size := dynamic[elf.DT_STRTAB][0], dynamic[elf.DT_STRSZ][0]
	if size == 0 || size > 1<<20 {
		return nil, fmt.Errorf("runtime string table size exceeds limit")
	}

	load, offset, err := mappedRange(file, base, size)
	if err != nil {
		return nil, fmt.Errorf("runtime string table mapping: %w", err)
	}

	data := make([]byte, int(size))
	if _, err := load.ReadAt(data, int64(offset)); err != nil { //nolint:gosec // mappedRange bounds offset to MaxInt64.
		return nil, fmt.Errorf("runtime string table: %w", err)
	}

	return data, nil
}

func mappedRange(file *elf.File, address, size uint64) (*elf.Prog, uint64, error) {
	if size == 0 || address > math.MaxUint64-size {
		return nil, 0, fmt.Errorf("invalid virtual address range")
	}

	end := address + size

	var selected *elf.Prog

	for _, program := range file.Progs {
		if program.Type != elf.PT_LOAD || program.Filesz == 0 {
			continue
		}

		if program.Vaddr > math.MaxUint64-program.Filesz {
			return nil, 0, fmt.Errorf("invalid load segment virtual range")
		}

		if program.Vaddr >= end || program.Vaddr+program.Filesz <= address {
			continue
		}

		if selected != nil {
			return nil, 0, fmt.Errorf("ambiguous load segments")
		}

		selected = program
	}

	if selected == nil {
		return nil, 0, fmt.Errorf("range is not file-backed")
	}

	if address < selected.Vaddr {
		return nil, 0, fmt.Errorf("range is not fully file-backed")
	}

	offset := address - selected.Vaddr
	if offset > selected.Filesz || size > selected.Filesz-offset || offset > math.MaxInt64 {
		return nil, 0, fmt.Errorf("range is not fully file-backed")
	}

	if selected.Off > math.MaxInt64-offset || size > math.MaxInt64-(selected.Off+offset) {
		return nil, 0, fmt.Errorf("invalid mapped file range")
	}

	return selected, offset, nil
}

func runtimeName(table []byte, offset uint64) ([]byte, error) {
	if offset >= uint64(len(table)) {
		return nil, fmt.Errorf("runtime string table offset")
	}

	name, _, ok := bytes.Cut(table[offset:], []byte{0})
	if !ok {
		return nil, fmt.Errorf("unterminated runtime string table name")
	}

	return name, nil
}

func checkLoader(file *elf.File, arch string) error {
	var loaders []string

	for _, program := range file.Progs {
		if program.Type != elf.PT_INTERP {
			continue
		}

		data, err := io.ReadAll(program.Open())
		if err != nil {
			return fmt.Errorf("linux main loader: %w", err)
		}

		loaders = append(loaders, string(bytes.TrimRight(data, "\x00")))
	}

	expected := "/lib64/ld-linux-x86-64.so.2"
	if arch == archARM64 {
		expected = "/lib/ld-linux-aarch64.so.1"
	}

	if !slices.Equal(loaders, []string{expected}) {
		return fmt.Errorf("linux main loader: %v", loaders)
	}

	return nil
}

func checkGLIBC(file *elf.File, library bool) error {
	symbols, err := file.DynamicSymbols()
	if err != nil && !errors.Is(err, elf.ErrNoSymbols) {
		return fmt.Errorf("linux dynamic symbols: %w", err)
	}

	floor, err := versionParts(os.Getenv("LIBKRUN_GLIBC_FLOOR"))
	if err != nil {
		return err
	}

	found := false

	for _, symbol := range symbols {
		match := glibcPattern.FindStringSubmatch(symbol.Version)
		if len(match) == 0 {
			continue
		}

		found = true

		parts, err := versionParts(match[1])
		if err != nil {
			return err
		}

		if slices.Compare(parts, floor) > 0 {
			return fmt.Errorf("glibc floor: %s", match[1])
		}
	}

	if library && !found {
		return fmt.Errorf("glibc floor: no versioned symbols")
	}

	return nil
}

func versionParts(version string) ([]int, error) {
	var parts []int

	for part := range strings.SplitSeq(version, ".") {
		value, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("glibc floor: %w", err)
		}

		parts = append(parts, value)
	}

	return parts, nil
}
