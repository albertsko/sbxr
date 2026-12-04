package main

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/crane"
)

const (
	requestTimeout = 5 * time.Minute
)

type options struct {
	arch      string
	cache     string
	imageLock string
}

type imageLock struct {
	repository string
	tag        string
	digest     string
}

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}
}

func run() error {
	opts := options{}
	flag.StringVar(&opts.arch, "arch", runtime.GOARCH, "target Linux architecture")
	flag.StringVar(&opts.cache, "cache", "", "cache directory")
	flag.StringVar(&opts.imageLock, "images", "images.lock", "image lock file")
	flag.Parse()

	if opts.cache == "" {
		return errors.New("cache directory is required")
	}

	if opts.arch != "amd64" && opts.arch != "arm64" {
		return fmt.Errorf("unsupported architecture %q", opts.arch)
	}

	images, err := readImageLocks(opts.imageLock, opts.arch)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(opts.cache, 0o700); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}

	ctx := context.Background()

	for _, locked := range images {
		if err := cacheImage(ctx, opts.cache, locked); err != nil {
			return err
		}
	}

	fmt.Println(opts.cache)

	return nil
}

func readImageLocks(path, arch string) ([]imageLock, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image lock: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	locks := make([]imageLock, 0)
	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) != 4 {
			return nil, fmt.Errorf("invalid image lock line %q", line)
		}

		digest := fields[2]
		if arch == "arm64" {
			digest = fields[3]
		}

		if !validDigest(digest) {
			return nil, fmt.Errorf("invalid image digest for %s:%s", fields[0], fields[1])
		}

		locks = append(locks, imageLock{
			repository: fields[0],
			tag:        fields[1],
			digest:     digest,
		})
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read image lock: %w", err)
	}

	return locks, nil
}

func cacheImage(ctx context.Context, cache string, locked imageLock) error {
	archive := filepath.Join(cache, strings.TrimPrefix(locked.digest, "sha256:")+".tar")
	if validImageArchive(archive) {
		return nil
	}

	_, _ = fmt.Fprintf(os.Stderr, "cache image %s:%s\n", locked.repository, locked.tag)

	pullCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	image, err := crane.Pull(
		locked.repository+"@"+locked.digest,
		crane.WithContext(pullCtx),
	)
	if err != nil {
		return fmt.Errorf("pull image %s@%s: %w", locked.repository, locked.digest, err)
	}

	temporary := archive + ".tmp"
	_ = os.Remove(temporary)

	if err := crane.Save(image, locked.repository+":"+locked.tag, temporary); err != nil {
		return fmt.Errorf("save image %s:%s: %w", locked.repository, locked.tag, err)
	}

	if err := verifyDockerArchive(temporary); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("verify image archive %s:%s: %w", locked.repository, locked.tag, err)
	}

	if err := os.Rename(temporary, archive); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("publish image archive %s:%s: %w", locked.repository, locked.tag, err)
	}

	return writeChecksum(archive)
}

func validImageArchive(path string) bool {
	if !validStoredChecksum(path) {
		return false
	}

	return verifyDockerArchive(path) == nil
}

func verifyDockerArchive(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open Docker archive: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	reader := tar.NewReader(file)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("docker archive has no manifest.json")
		}

		if err != nil {
			return fmt.Errorf("read Docker archive: %w", err)
		}

		if header.Name == "manifest.json" && header.Typeflag == tar.TypeReg {
			return nil
		}
	}
}

func validStoredChecksum(path string) bool {
	expected, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return false
	}

	return validFileDigest(path, "sha256:"+strings.TrimSpace(string(expected)))
}

func validFileDigest(path, digest string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() {
		_ = file.Close()
	}()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return false
	}

	return hex.EncodeToString(hash.Sum(nil)) == strings.TrimPrefix(digest, "sha256:")
}

func writeChecksum(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open cached archive: %w", err)
	}

	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)

	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return fmt.Errorf("hash cached archive: %w", err)
	}

	temporary := path + ".sha256.tmp"

	checksum := hex.EncodeToString(hash.Sum(nil)) + "\n"
	if err := os.WriteFile(temporary, []byte(checksum), 0o600); err != nil {
		return fmt.Errorf("write cached archive checksum: %w", err)
	}

	if err := os.Rename(temporary, path+".sha256"); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("publish cached archive checksum: %w", err)
	}

	return nil
}

func validDigest(value string) bool {
	if len(value) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(value, "sha256:") {
		return false
	}

	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))

	return err == nil
}
