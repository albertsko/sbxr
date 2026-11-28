package cli

import (
	"bytes"
	"errors"
	"testing"

	"github.com/albertsko/sbxr/internal/proto/api"
)

func TestPromptAllowed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		inputTerminal bool
		errorTerminal bool
		jsonOutput    bool
		yes           bool
		ci            bool
		want          bool
	}{
		{
			name:          "interactive",
			inputTerminal: true,
			errorTerminal: true,
			want:          true,
		},
		{name: "stdin is not terminal", inputTerminal: false, errorTerminal: true, want: false},
		{name: "stderr is not terminal", inputTerminal: true, errorTerminal: false, want: false},
		{
			name:          "JSON",
			inputTerminal: true,
			errorTerminal: true,
			jsonOutput:    true,
			want:          false,
		},
		{
			name:          "yes flag",
			inputTerminal: true,
			errorTerminal: true,
			yes:           true,
			want:          false,
		},
		{
			name:          "CI",
			inputTerminal: true,
			errorTerminal: true,
			ci:            true,
			want:          false,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := PromptAllowed(
				testCase.inputTerminal,
				testCase.errorTerminal,
				testCase.jsonOutput,
				testCase.yes,
				testCase.ci,
			)
			if got != testCase.want {
				t.Errorf("PromptAllowed() = %t, want %t", got, testCase.want)
			}
		})
	}
}

func TestConfirm(t *testing.T) {
	t.Parallel()

	var prompt bytes.Buffer

	confirmed, err := Confirm(ConfirmOptions{
		Input:         bytes.NewBufferString("yes\n"),
		ErrorOutput:   &prompt,
		Prompt:        "Remove host dev?",
		RequiredFlag:  "--yes",
		Yes:           false,
		JSON:          false,
		CI:            false,
		InputTerminal: true,
		ErrorTerminal: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if !confirmed {
		t.Error("Confirm() = false, want true")
	}

	if got, want := prompt.String(), "Remove host dev? [y/N] "; got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
}

func TestConfirmRequiresFlagWhenPromptUnavailable(t *testing.T) {
	t.Parallel()

	_, err := Confirm(ConfirmOptions{
		Input:         bytes.NewReader(nil),
		ErrorOutput:   &bytes.Buffer{},
		Prompt:        "Remove host dev?",
		RequiredFlag:  "--yes",
		Yes:           false,
		JSON:          true,
		CI:            false,
		InputTerminal: true,
		ErrorTerminal: true,
	})
	if err == nil {
		t.Fatal("Confirm() error = nil, want usage error")
	}

	if code := Code(err); code != api.ErrorCodeUsage {
		t.Errorf("Code(error) = %q, want %q", code, api.ErrorCodeUsage)
	}

	if !errors.Is(err, NewError(api.ErrorCodeUsage, "")) {
		t.Errorf("error %v does not match usage category", err)
	}
}
