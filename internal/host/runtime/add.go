package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/pflag"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/disk"
	"github.com/albertsko/sbxr/internal/host/engine"
	"github.com/albertsko/sbxr/internal/host/image"
	"github.com/albertsko/sbxr/internal/host/registry"
)

func add(ctx context.Context, store config.Store, args []string, in io.Reader, out io.Writer) error {
	settings := config.Defaults(true)
	flags := pflag.NewFlagSet("add", pflag.ContinueOnError)
	flags.IntVar(&settings.CPU, "cpu", settings.CPU, "virtual CPU count")
	flags.StringVar(&settings.Mem, "mem", settings.Mem, "memory size")
	size := flags.String("disk", config.DefaultDisk, "disk capacity")
	source, ref := "", config.DefaultImage

	for _, kind := range []string{"archive", "image", "from-registry", "from-docker", "from-podman"} {
		flags.Func(kind, "image source", func(value string) error {
			if source != "" || value == "" {
				return errors.New("choose only one nonempty image source")
			}

			source, ref = kind, value

			return nil
		})
	}

	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("add: %w", err)
	}

	if flags.NArg() != 1 {
		return errors.New("usage: sbxr add NAME [SOURCE] [--cpu N] [--mem SIZE] [--disk SIZE]")
	}

	name := flags.Arg(0)
	if err := config.ValidateName(name); err != nil {
		return fmt.Errorf("add: %w", err)
	}

	if err := settings.Validate(); err != nil {
		return fmt.Errorf("add settings: %w", err)
	}

	capacity, err := config.ParseSize(*size)
	if err != nil {
		return fmt.Errorf("disk: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("add: %w", err)
	}

	settings.Docker = source == ""

	archive, chosen, err := resolveImage(ctx, source, ref, capacity, in)
	if err != nil {
		return fmt.Errorf("resolve image %q: %w", ref, err)
	}

	defer func() { _ = archive.Close() }()

	p := archive.Process
	meta := config.Metadata{
		Name: name, Source: chosen + ":" + ref, Digest: archive.Digest, Arch: archive.Architecture, Disk: *size,
		Entrypoint: p.Entrypoint, Cmd: p.Cmd, Env: p.Env, User: p.User, WorkingDir: p.WorkingDir, StopSignal: p.StopSignal,
	}

	if err := store.Create(meta, settings, func(dir string) error {
		return installArchive(ctx, dir, capacity, archive)
	}); err != nil {
		return fmt.Errorf("install %q: %w", name, err)
	}

	if _, err := fmt.Fprintf(out, "Added %s from %s (%s)\n", name, meta.Source, meta.Digest); err != nil {
		return fmt.Errorf("report installation: %w", err)
	}

	return nil
}

func resolveImage(ctx context.Context, source, ref string, limit int64, in io.Reader) (*image.Archive, string, error) {
	const registrySource = "registry"

	sources := []string{strings.TrimPrefix(source, "from-")}
	if source == "" {
		sources = []string{registrySource}
	}

	if source == "image" {
		sources = []string{registrySource, "docker", "podman"}
	}

	for _, kind := range sources {
		var (
			archive *image.Archive
			err     error
		)

		switch kind {
		case "archive":
			archive, err = openArchive(ref, in, limit)
		case registrySource:
			archive, err = registry.Open(ctx, ref, limit)
		default:
			archive, err = engine.Open(ctx, kind, ref, limit)
		}

		if err == nil {
			return archive, kind, nil
		}

		if len(sources) == 1 || (!errors.Is(err, registry.ErrMissing) && !errors.Is(err, engine.ErrMissing)) {
			return nil, "", fmt.Errorf("%s: %w", kind, err)
		}
	}

	return nil, "", errors.New("image not found in registry, Docker or Podman")
}

func openArchive(ref string, in io.Reader, limit int64) (*image.Archive, error) {
	if ref != "-" {
		file, err := os.Open(ref)
		if err != nil {
			return nil, fmt.Errorf("open image archive: %w", err)
		}
		defer func() { _ = file.Close() }()

		in = file
	}

	archive, err := image.OpenArchive(in, limit)
	if err != nil {
		return nil, fmt.Errorf("verify archive: %w", err)
	}

	return archive, nil
}

func installArchive(ctx context.Context, dir string, capacity int64, archive *image.Archive) error {
	// Each layer reader expires after its callback. Keep all layers in one private file.
	spool, err := os.CreateTemp(dir, ".layers-*")
	if err != nil {
		return fmt.Errorf("create layer spool: %w", err)
	}
	defer func() { _ = spool.Close() }()

	if err := os.Remove(spool.Name()); err != nil {
		return fmt.Errorf("unlink layer spool: %w", err)
	}

	var (
		layers []io.Reader
		offset int64
	)

	err = archive.StreamLayers(func(r io.Reader) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("spool layer: %w", err)
		}

		n, err := io.Copy(spool, r)
		if err != nil {
			return fmt.Errorf("spool layer: %w", err)
		}

		layers = append(layers, io.NewSectionReader(spool, offset, n))
		offset += n

		return nil
	})
	if err != nil {
		return fmt.Errorf("prepare image layers: %w", err)
	}

	if err := disk.Create(ctx, filepath.Join(dir, "disk.raw"), capacity, layers); err != nil {
		return fmt.Errorf("create disk: %w", err)
	}

	return nil
}
