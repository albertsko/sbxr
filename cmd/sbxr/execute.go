package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"charm.land/fang/v2"
	"github.com/spf13/cobra"
)

// executeCommand is the only Fang integration point. SBXR_PLAIN_COBRA=1 keeps
// a runtime fallback for diagnosing Fang-specific behavior.
func executeCommand(
	ctx context.Context,
	root *cobra.Command,
	environ []string,
	handleError func(error),
) error {
	if environmentValue(environ, "SBXR_PLAIN_COBRA") == "1" {
		err := root.ExecuteContext(ctx)
		if err != nil {
			handleError(err)
			return fmt.Errorf("execute command: %w", err)
		}

		return nil
	}

	err := fang.Execute(
		ctx,
		root,
		fang.WithVersion(root.Version),
		fang.WithErrorHandler(func(_ io.Writer, _ fang.Styles, err error) {
			handleError(err)
		}),
	)
	if err != nil {
		return fmt.Errorf("execute command: %w", err)
	}

	return nil
}

func environmentValue(environ []string, name string) string {
	prefix := name + "="
	for _, entry := range environ {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}

	return ""
}
