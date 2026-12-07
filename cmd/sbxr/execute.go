package main

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
)

func executeCommand(ctx context.Context, root *cobra.Command) error {
	if err := root.ExecuteContext(ctx); err != nil {
		return fmt.Errorf("execute command: %w", err)
	}

	return nil
}
