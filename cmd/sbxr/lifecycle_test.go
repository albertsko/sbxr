package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestListEmptyJSONSucceeds(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	var output bytes.Buffer

	err := run([]string{"vm", "ls", "--json"}, &output, io.Discard)
	if err != nil || strings.TrimSpace(output.String()) != "[]" {
		t.Fatalf("empty list: error=%v output=%q", err, output.String())
	}
}
