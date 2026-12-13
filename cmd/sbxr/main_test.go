package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	t.Parallel()

	const dev = "dev"

	for _, tt := range []struct{ linked, installed, want string }{
		{"1.2.3", "v9.9.9", "1.2.3"},
		{dev, "v1.4.0", "v1.4.0"},
		{dev, "(devel)", dev},
		{dev, "", dev},
	} {
		info := &debug.BuildInfo{Main: debug.Module{Version: tt.installed}}
		if got := resolveVersion(tt.linked, info); got != tt.want {
			t.Errorf("resolveVersion(%q, %q) = %q, want %q", tt.linked, tt.installed, got, tt.want)
		}
	}

	if got := resolveVersion(dev, nil); got != dev {
		t.Errorf("version without build info = %q, want dev", got)
	}
}
