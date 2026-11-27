// Command testresult validates a go test -json stream and prints its test output.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := check(os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}
}

func check(input io.Reader, output io.Writer) error {
	dec := json.NewDecoder(input)

	var (
		passed          int
		skipped, failed bool
	)

	for {
		var event struct{ Action, Test, Output string }

		err := dec.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return fmt.Errorf("decode go test results: %w", err)
		}

		if event.Output != "" {
			if _, err := io.WriteString(output, event.Output); err != nil {
				return fmt.Errorf("write test output: %w", err)
			}
		}

		switch event.Action {
		case "pass":
			if event.Test != "" {
				passed++
			}
		case "fail":
			failed = true
		case "skip":
			if event.Test != "" {
				skipped = true
			}
		}
	}

	if failed || skipped || passed == 0 {
		return fmt.Errorf("test gate failed (passed=%d, failure=%t, skipped=%t)", passed, failed, skipped)
	}

	return nil
}
