package cli

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/albertsko/sbxr/internal/proto/api"
)

// ConfirmOptions controls one destructive-action prompt.
type ConfirmOptions struct {
	Input         io.Reader
	ErrorOutput   io.Writer
	Prompt        string
	RequiredFlag  string
	Yes           bool
	JSON          bool
	CI            bool
	InputTerminal bool
	ErrorTerminal bool
}

// PromptAllowed reports whether a command may prompt.
func PromptAllowed(inputTerminal, errorTerminal, jsonOutput, yes, ci bool) bool {
	return inputTerminal && errorTerminal && !jsonOutput && !yes && !ci
}

// Confirm asks one plain yes-or-no question or requires the equivalent flag.
func Confirm(options ConfirmOptions) (bool, error) {
	if options.Yes {
		return true, nil
	}

	if !PromptAllowed(
		options.InputTerminal,
		options.ErrorTerminal,
		options.JSON,
		options.Yes,
		options.CI,
	) {
		return false, NewError(
			api.ErrorCodeUsage,
			fmt.Sprintf("%s is required when prompts are unavailable", options.RequiredFlag),
		)
	}

	if _, err := fmt.Fprintf(options.ErrorOutput, "%s [y/N] ", options.Prompt); err != nil {
		return false, fmt.Errorf("write prompt: %w", err)
	}

	answer, err := bufio.NewReader(options.Input).ReadString('\n')
	if err != nil && len(answer) == 0 {
		return false, fmt.Errorf("read prompt: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}
