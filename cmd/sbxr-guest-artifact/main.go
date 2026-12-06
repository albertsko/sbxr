// Command sbxr-guest-artifact stages and publishes guest OCI artifacts.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/albertsko/sbxr/internal/guestdist"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout)

	stop()

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("expected pack, pack-source, push or seed")
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	switch args[0] {
	case "packages":
		return packages(ctx, flags, args[1:], out)
	case "verify-release", "publish-release":
		return release(ctx, flags, args[1:], args[0] == "publish-release")
	case "pack-source":
		return packSource(ctx, flags, args[1:], out)
	case "seed":
		dir := flags.String("layout", "", "local OCI layout directory")

		digest := flags.String("digest", "", "pinned guest index digest")
		if err := flags.Parse(args[1:]); err != nil {
			return fmt.Errorf("seed flags: %w", err)
		}

		if *dir == "" || *digest == "" || flags.NArg() != 0 {
			return fmt.Errorf("seed requires --layout and --digest")
		}

		dirs, err := paths.Resolve()
		if err != nil {
			return fmt.Errorf("resolve seed directories: %w", err)
		}

		ref, err := guestdist.NewStore(dirs.Cache, dirs.State).Seed(ctx, *dir, *digest)
		if err != nil {
			return fmt.Errorf("seed guest: %w", err)
		}

		_, err = fmt.Fprintln(out, ref.Version, ref.Digest)
		if err != nil {
			return fmt.Errorf("write seeded identity: %w", err)
		}

		return nil
	case "pack":
		version := flags.String("version", "", "release version including v")
		images := flags.String("images", "", "directory containing linux-amd64 and linux-arm64")

		dest := flags.String("out", "", "new OCI layout directory")
		if err := flags.Parse(args[1:]); err != nil {
			return fmt.Errorf("pack flags: %w", err)
		}

		if *version == "" || *images == "" || *dest == "" || flags.NArg() != 0 {
			return fmt.Errorf("pack requires --version, --images and --out")
		}

		digest, err := guestdist.Pack(ctx, *version, *images, *dest)
		if err != nil {
			return fmt.Errorf("pack guest: %w", err)
		}

		if _, err := fmt.Fprintln(out, digest); err != nil {
			return fmt.Errorf("write digest: %w", err)
		}

		return nil
	case "push":
		dir := flags.String("layout", "", "OCI layout directory")

		ref := flags.String("ref", "", "production repository and tag")
		if err := flags.Parse(args[1:]); err != nil {
			return fmt.Errorf("push flags: %w", err)
		}

		if *dir == "" || *ref == "" || flags.NArg() != 0 {
			return fmt.Errorf("push requires --layout and --ref")
		}

		if err := guestdist.Push(ctx, *dir, *ref); err != nil {
			return fmt.Errorf("push guest: %w", err)
		}

		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func packages(ctx context.Context, flags *flag.FlagSet, args []string, out io.Writer) error {
	ref := flags.String("ref", "", "immutable source manifest reference")
	digest := flags.String("guest-digest", "", "bound guest index digest")

	arch := flags.String("arch", "", "package architecture")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("packages flags: %w", err)
	}

	if *ref == "" || *digest == "" || (*arch != "amd64" && *arch != "arm64") || flags.NArg() != 0 {
		return fmt.Errorf("packages requires --ref, --guest-digest and --arch")
	}

	source, err := name.NewDigest(*ref)
	if err != nil {
		return fmt.Errorf("source digest reference: %w", err)
	}

	image, err := remote.Image(source, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous))
	if err != nil {
		return fmt.Errorf("read source manifest: %w", err)
	}

	data, err := guestdist.SourcePackages(ctx, image, *digest, *arch)
	if err != nil {
		return fmt.Errorf("verify packages: %w", err)
	}

	if _, err := out.Write(data); err != nil {
		return fmt.Errorf("write packages: %w", err)
	}

	return nil
}

func packSource(ctx context.Context, flags *flag.FlagSet, args []string, out io.Writer) error {
	version := flags.String("version", "", "release version including v")
	dir := flags.String("dir", "", "verified merged source directory")
	digest := flags.String("guest-digest", "", "guest index digest")

	dest := flags.String("out", "", "new source OCI layout")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("pack-source flags: %w", err)
	}

	if *version == "" || *dir == "" || *digest == "" || *dest == "" || flags.NArg() != 0 {
		return fmt.Errorf("pack-source requires --version, --dir, --guest-digest and --out")
	}

	result, err := guestdist.PackSource(ctx, *version, *dir, *digest, *dest)
	if err != nil {
		return fmt.Errorf("pack source: %w", err)
	}

	if _, err := fmt.Fprintln(out, result); err != nil {
		return fmt.Errorf("write source digest: %w", err)
	}

	return nil
}
