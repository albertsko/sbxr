package debug

import (
	"bytes"
	"strings"
	"testing"
)

func TestRedactNestedFields(t *testing.T) {
	t.Parallel()

	var data bytes.Buffer

	logger := Logger(&data).With("vm", "demo").WithGroup("request")
	logger.WarnContext(t.Context(), "rejected", "Authorization", "untrusted-value", "token", "untrusted-value")

	if strings.Contains(data.String(), "untrusted-value") || !strings.Contains(data.String(), `"vm":"demo"`) {
		t.Fatal("expected redacted fields and VM identity")
	}
}
