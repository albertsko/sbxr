package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/albertsko/sbxr/internal/guestdist"
)

func release(ctx context.Context, flags *flag.FlagSet, args []string, publish bool) error {
	record := flags.String("record", "", "verified candidate record")
	guest := flags.String("guest-layout", "", "exact guest layout")

	source := flags.String("source-layout", "", "exact source layout")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("release flags: %w", err)
	}

	if *record == "" || *guest == "" || *source == "" || flags.NArg() != 0 {
		return fmt.Errorf("release requires --record, --guest-layout and --source-layout")
	}

	data, err := os.ReadFile(*record) //nolint:gosec // Explicit local CLI input, not a server path.
	if err != nil {
		return fmt.Errorf("release record: %w", err)
	}

	var r guestdist.Release
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("decode release record: %w", err)
	}

	r.GuestLayout, r.SourceLayout = *guest, *source
	if !publish {
		if err := guestdist.VerifyRelease(ctx, r); err != nil {
			return fmt.Errorf("verify release: %w", err)
		}

		return nil
	}

	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("GITHUB_REPOSITORY") != "albertsko/sbxr" {
		return fmt.Errorf("publication is restricted to the protected release workflow")
	}

	if err := guestdist.PublishRelease(ctx, r); err != nil {
		return fmt.Errorf("publish release: %w", err)
	}

	return nil
}
