package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestHelpAndVersion(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ args, want string }{
		{"", "Usage:"},
		{"-h", "sbxr add"},
		{"--help", "status"},
		{"help add", "--archive"},
		{"exec --help", "COMMAND"},
		{"--version", "v1.2.3"},
		{"-v", "v1.2.3"},
	} {
		var out, diag bytes.Buffer

		code := Run(t.Context(), "v1.2.3", nil, strings.Fields(tt.args), nil, &out, &diag)
		if code != 0 || diag.Len() != 0 || !strings.Contains(out.String(), tt.want) || strings.Contains(out.String(), "_owner") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", tt.args, code, out.String(), diag.String())
		}
	}
}

func TestRuntimeArguments(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"exec", "dev", "--", "cmd", "-h", "--help", "--", "", "two words"},
		{"add", "vm", "--archive", "-"},
		{"doctor", "--json"},
		{"stop", "--force"},
		{"start", "--ssh-agent"},
		{"sh"},
		{"rm", "dev"},
		{"_owner", "--fd", "3"},
	} {
		want := slices.Clone(args)
		in := strings.NewReader("input")

		var out, diag bytes.Buffer

		run := func(_ context.Context, got []string, r io.Reader, w, d io.Writer) (int, error) {
			if !slices.Equal(got, want) || r != in || w != &out || d != &diag {
				t.Fatalf("runtime received %q or wrong streams, want %q and original streams", got, want)
			}

			return 42, nil
		}

		if code := Run(t.Context(), "dev", run, args, in, &out, &diag); code != 42 || diag.Len() != 0 {
			t.Errorf("%q: code %d, stderr %q", want, code, diag.String())
		}
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()

	run := func(context.Context, []string, io.Reader, io.Writer, io.Writer) (int, error) {
		return 70, errors.New("assertion failed")
	}

	for _, tt := range []struct {
		arg  string
		want int
	}{{"doctor", 70}, {"missing", 1}, {"--bad", 1}} {
		var out, diag bytes.Buffer

		if code := Run(t.Context(), "dev", run, []string{tt.arg}, nil, &out, &diag); code != tt.want || out.Len() != 0 || diag.Len() == 0 {
			t.Errorf("%q: code %d, stdout %q, stderr %q", tt.arg, code, out.String(), diag.String())
		}
	}
}
