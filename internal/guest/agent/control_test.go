package agent

import "testing"

func TestSystemdShutdownAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goarch string
		want   string
	}{
		{goarch: "amd64", want: "reboot"},
		{goarch: "arm64", want: "poweroff"},
	}

	for _, tt := range tests {
		t.Run(tt.goarch, func(t *testing.T) {
			t.Parallel()

			if got := systemdShutdownAction(tt.goarch); got != tt.want {
				t.Errorf("systemdShutdownAction(%q) = %q, want %q", tt.goarch, got, tt.want)
			}
		})
	}
}
