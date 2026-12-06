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
		return fmt.Errorf("expected pack or push")
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	switch args[0] {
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
