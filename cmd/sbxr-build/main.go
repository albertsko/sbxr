// Command sbxr-build provides internal artifact checks for build scripts.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/build/imagecache"
	"github.com/albertsko/sbxr/internal/build/initramfs"
	"github.com/albertsko/sbxr/internal/build/kernel"
	"github.com/albertsko/sbxr/internal/build/oci"
	"github.com/albertsko/sbxr/internal/build/release"
	"github.com/albertsko/sbxr/internal/build/rootfs"
)

var errUsage = errors.New(
	"usage: sbxr-build <kernel-config|kernel-format|kernel-manifest|oci-normalize|" +
		"initramfs|kernel-stage|rootfs-verify|image-prune|release-check-archives|release-check-candidate> <arguments>",
)

func main() {
	if len(os.Args) < 2 {
		finish(errUsage)
		return
	}

	var err error

	switch os.Args[1] {
	case "kernel-config":
		err = checkConfig(os.Args[2:])
	case "kernel-format":
		err = checkFormat(os.Args[2:])
	case "kernel-manifest":
		err = writeManifest(os.Args[2:])
	case "oci-normalize":
		err = normalize(os.Args[2:])
	case "initramfs":
		err = writeInitramfs(os.Args[2:])
	case "kernel-stage", "rootfs-verify", "image-prune":
		err = imageCommand(os.Args[1], os.Args[2:])
	case "release-check-archives", "release-check-candidate":
		err = releaseCommand(os.Args[1], os.Args[2:])
	default:
		err = errUsage
	}

	finish(err)
}

func releaseCommand(command string, args []string) error {
	if command == "release-check-candidate" && len(args) == 1 {
		if err := release.CheckCandidate(args[0]); err != nil {
			return fmt.Errorf("release candidate: %w", err)
		}

		return nil
	}

	if command != "release-check-archives" || len(args) != 2 {
		return errUsage
	}

	if err := release.CheckArchives(args[0], args[1]); err != nil {
		return fmt.Errorf("release archives: %w", err)
	}

	digests := make(map[string]string)

	for _, target := range []string{"darwin_arm64", "linux_amd64", "linux_arm64"} {
		name := "sbxr_" + args[1] + "_" + target + ".tar.gz"

		digest, err := releaseArchiveDigest(filepath.Join(args[0], name))
		if err != nil {
			return err
		}

		digests[name] = digest
	}

	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")

	if err := encoder.Encode(digests); err != nil {
		return fmt.Errorf("write archive digests: %w", err)
	}

	return nil
}

func releaseArchiveDigest(path string) (string, error) {
	file, err := os.Open(path) //nolint:gosec // The CLI intentionally reads caller-selected build outputs.
	if err != nil {
		return "", fmt.Errorf("open archive: %w", err)
	}
	defer func() { _ = file.Close() }() // Read-only close cannot affect the digest.

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash archive: %w", err)
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func imageCommand(command string, args []string) error {
	switch {
	case command == "kernel-stage" && len(args) == 3:
		if err := kernel.Stage(args[0], args[1], args[2]); err != nil {
			return fmt.Errorf("kernel stage: %w", err)
		}

		fmt.Println(os.Getenv("KERNEL_VERSION") + "-" + os.Getenv("KERNEL_REVISION"))

		return nil
	case command == "rootfs-verify" && len(args) == 2:
		if err := rootfs.Verify(args[0], args[1]); err != nil {
			return fmt.Errorf("rootfs verify: %w", err)
		}

		return nil
	case command == "image-prune" && len(args) == 1:
		home := os.Getenv("XDG_CACHE_HOME")
		if home == "" {
			userHome, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("user home: %w", err)
			}

			home = userHome + "/.cache"
		}

		if err := imagecache.Prune(home, args[0], time.Now()); err != nil {
			return fmt.Errorf("image prune: %w", err)
		}

		return nil
	default:
		return errUsage
	}
}

func writeInitramfs(args []string) error {
	flags := flag.NewFlagSet("initramfs", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	busybox := flags.String("busybox", "", "static BusyBox")
	init := flags.String("init", "", "init script")
	epochText := flags.String("epoch", "", "archive timestamp")

	out := flags.String("out", "", "output archive")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	if flags.NArg() != 0 || *busybox == "" || *init == "" || *out == "" || *epochText == "" {
		return errUsage
	}

	epoch, err := strconv.ParseInt(*epochText, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: epoch: %w", errUsage, err)
	}

	var archive bytes.Buffer
	if err := initramfs.Write(&archive, *busybox, *init, epoch); err != nil {
		return fmt.Errorf("initramfs: %w", err)
	}

	if err := os.WriteFile(*out, archive.Bytes(), 0o666); err != nil { //nolint:gosec // Public output honors caller umask.
		return fmt.Errorf("write initramfs: %w", err)
	}

	return nil
}

func finish(err error) {
	if err == nil {
		return
	}

	fmt.Fprintln(os.Stderr, err)

	code := 1
	if errors.Is(err, errUsage) {
		code = 2
	}

	os.Exit(code)
}

func parseFlags(flags *flag.FlagSet, args []string, maximum int) ([]string, error) {
	flags.SetOutput(io.Discard)

	options := make([]string, 0, len(args))

	positionals := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}

		if !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}

		options = append(options, arg)
		if !strings.Contains(arg, "=") && i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}

	if err := flags.Parse(options); err != nil {
		return nil, fmt.Errorf("%w: %w", errUsage, err)
	}

	if flags.NArg() != 0 || len(positionals) < 2 || len(positionals) > maximum ||
		(positionals[0] != "arm64" && positionals[0] != "amd64") {
		return nil, errUsage
	}

	return positionals, nil
}

func checkConfig(args []string) error {
	flags := flag.NewFlagSet("kernel-config", flag.ContinueOnError)
	directory := flags.String("config-dir", "scripts/guest-kernel/config", "configuration fragment directory")

	args, err := parseFlags(flags, args, 2)
	if err != nil {
		return err
	}

	data, err := os.ReadFile(args[1]) //nolint:gosec // This internal CLI intentionally reads caller-selected files.
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}

	if err := kernel.CheckConfig(args[0], data, os.DirFS(*directory)); err != nil {
		return fmt.Errorf("config: %w", err)
	}

	return nil
}

func checkFormat(args []string) error {
	flags := flag.NewFlagSet("kernel-format", flag.ContinueOnError)
	ramText := flags.String("ram-bytes", "536870912", "guest RAM bytes (decimal)")
	initrdText := flags.String("initrd-bytes", "33554432", "initrd bytes (decimal)")

	args, err := parseFlags(flags, args, 2)
	if err != nil {
		return err
	}

	ram, err := strconv.ParseUint(*ramText, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: ram-bytes: %w", errUsage, err)
	}

	initrd, err := strconv.ParseUint(*initrdText, 10, 64)
	if err != nil {
		return fmt.Errorf("%w: initrd-bytes: %w", errUsage, err)
	}

	data, err := os.ReadFile(args[1]) //nolint:gosec // This internal CLI intentionally reads caller-selected files.
	if err != nil {
		return fmt.Errorf("read kernel: %w", err)
	}

	if err := kernel.CheckFormat(args[0], data, ram, initrd); err != nil {
		return fmt.Errorf("%s: %w", args[1], err)
	}

	return nil
}

func writeManifest(args []string) error {
	args, err := parseFlags(flag.NewFlagSet("kernel-manifest", flag.ContinueOnError), args, 2)
	if err != nil {
		return err
	}

	if err := kernel.WriteManifest(os.Stdout, args[0], args[1], os.DirFS(".")); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}

	return nil
}

func normalize(args []string) error {
	args, err := parseFlags(flag.NewFlagSet("oci-normalize", flag.ContinueOnError), args, 3)
	if err != nil {
		return err
	}

	destination := ""
	if len(args) == 3 {
		destination = args[2]
	}

	digest, err := oci.Normalize(args[0], args[1], destination)
	if err != nil {
		return fmt.Errorf("normalize: %w", err)
	}

	if _, err := fmt.Fprintln(os.Stdout, digest); err != nil {
		return fmt.Errorf("write digest: %w", err)
	}

	return nil
}
