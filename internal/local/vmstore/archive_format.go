package vmstore

import (
	"archive/tar"
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	archiveVersion       = 1
	archiveManifestName  = "manifest.json"
	archiveConfigName    = "vm.json"
	archiveDiskName      = "disk.raw"
	archiveManifestLimit = 64 << 10
	archiveConfigLimit   = 1 << 20
	archiveDiskLimit     = 1 << 40
)

var archiveDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type archiveManifest struct {
	Version int         `json:"version"`
	BootABI int         `json:"boot_abi"`
	Arch    string      `json:"arch"`
	Config  archiveFile `json:"config"`
	Disk    archiveFile `json:"disk"`
}

type archiveFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func decodeManifest(data []byte, hostArch string) (archiveManifest, error) {
	if len(data) > archiveManifestLimit {
		return archiveManifest{}, errors.New("archive manifest exceeds 64 KiB")
	}

	var manifest archiveManifest
	if err := json.Unmarshal(data, &manifest, json.RejectUnknownMembers(true)); err != nil {
		return archiveManifest{}, fmt.Errorf("decode archive manifest: %w", err)
	}

	if manifest.Version != archiveVersion {
		return archiveManifest{}, errors.New("unsupported archive version")
	}

	if manifest.BootABI != vm.BootABI {
		return archiveManifest{}, errors.New("unsupported archive boot ABI")
	}

	if (manifest.Arch != "arm64" && manifest.Arch != "amd64") || manifest.Arch != hostArch {
		return archiveManifest{}, fmt.Errorf(
			"archive architecture %q is not compatible with host architecture %q",
			manifest.Arch,
			hostArch,
		)
	}

	if manifest.Config.Size <= 0 || manifest.Config.Size > archiveConfigLimit {
		return archiveManifest{}, errors.New("archive config size must be positive and at most 1 MiB")
	}

	if manifest.Disk.Size <= 0 || manifest.Disk.Size > archiveDiskLimit {
		return archiveManifest{}, errors.New("archive disk size must be positive and at most 1 TiB")
	}

	if !archiveDigestPattern.MatchString(manifest.Config.SHA256) ||
		!archiveDigestPattern.MatchString(manifest.Disk.SHA256) {
		return archiveManifest{}, errors.New("archive digests must be sha256 followed by 64 lowercase hex digits")
	}

	return manifest, nil
}

func decodeArchiveConfig(data []byte, hostArch string) (vm.Config, error) {
	if len(data) > archiveConfigLimit {
		return vm.Config{}, errors.New("archive config exceeds 1 MiB")
	}

	var config vm.Config
	if err := json.Unmarshal(data, &config, json.RejectUnknownMembers(true)); err != nil {
		return vm.Config{}, fmt.Errorf("decode archive config: %w", err)
	}

	if err := config.Validate(hostArch); err != nil {
		return vm.Config{}, fmt.Errorf("validate archive config: %w", err)
	}

	if config.DiskGiB > archiveDiskLimit>>30 {
		return vm.Config{}, errors.New("archive disk exceeds 1 TiB")
	}

	return config, nil
}

// readArchiveHeader reads one physical header, without interpreting extension records.
// The caller consumes the payload and zero padding before reading the next header.
// Only a complete two-block zero terminator returns io.EOF.
func readArchiveHeader(r io.Reader) (*tar.Header, error) {
	var block [512]byte
	if err := readArchiveBlock(r, &block); err != nil {
		return nil, fmt.Errorf("read archive header: %w", err)
	}

	if block == [512]byte{} {
		if err := readArchiveBlock(r, &block); err != nil {
			return nil, fmt.Errorf("read archive terminator: %w", err)
		}

		if block != [512]byte{} {
			return nil, errors.New("archive terminator requires two zero blocks")
		}

		return nil, io.EOF
	}

	if block[156] != tar.TypeReg && block[156] != 0 {
		return nil, errors.New("archive member must be a physical regular file")
	}

	header, err := tar.NewReader(bytes.NewReader(block[:])).Next()
	if err != nil {
		return nil, fmt.Errorf("decode archive header: %w", err)
	}

	if header.Format != tar.FormatUSTAR && header.Format != tar.FormatGNU {
		return nil, errors.New("archive header must use USTAR or GNU format")
	}

	if header.Linkname != "" {
		return nil, errors.New("archive member must not have a link target")
	}

	var limit int64

	switch header.Name {
	case archiveManifestName:
		limit = archiveManifestLimit
	case archiveConfigName:
		limit = archiveConfigLimit
	case archiveDiskName:
		limit = archiveDiskLimit
	default:
		return nil, fmt.Errorf("unexpected archive member %q", header.Name)
	}

	if header.Size <= 0 || header.Size > limit {
		return nil, fmt.Errorf("invalid archive member size for %s", header.Name)
	}

	return header, nil
}

//nolint:wrapcheck // The caller adds header or terminator context to the read error.
func readArchiveBlock(r io.Reader, block *[512]byte) error {
	_, err := io.ReadFull(r, block[:])
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}

	return err
}
