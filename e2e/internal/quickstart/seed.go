package quickstart

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func (r *runner) seedRelease(ctx context.Context, tool, layout, digest string) error {
	if !filepath.IsAbs(tool) || !filepath.IsAbs(layout) ||
		!regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(digest) {
		return errors.New("release seed requires absolute tool/layout and exact index digest")
	}

	entries, err := os.ReadDir(r.vars["XDG_CACHE_HOME"])
	if err != nil {
		return fmt.Errorf("inspect private cache: %w", err)
	}

	if len(entries) != 0 {
		return errors.New("release seed requires an initially empty cache")
	}

	if _, err := r.command(ctx, true, tool, "seed", "--layout", layout, "--digest", digest); err != nil {
		return err
	}

	doctor, err := r.command(ctx, true, filepath.Join(r.env.Prefix, "bin", "sbxr"), "doctor")
	if err != nil {
		return err
	}

	if !strings.Contains(doctor.stdout, digest) || !strings.Contains(doctor.stdout, "cache verified") {
		return errors.New("installed release doctor does not name compiled guest digest")
	}

	fmt.Printf("quickstart: exact guest %s\n", digest)

	return nil
}
