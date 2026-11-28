package vmm

import "testing"

const requiredCmdline = "console=hvc0 rdinit=/init panic=-1"

func TestBuildCmdline(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		extra   string
		want    string
		wantErr bool
	}{
		{
			name: "required only",
			want: requiredCmdline,
		},
		{
			name:  "additional arguments",
			extra: "quiet  sbxr.data_init=blank",
			want:  "console=hvc0 rdinit=/init panic=-1 quiet sbxr.data_init=blank",
		},
		{
			name:  "quoted argument keeps spaces",
			extra: `systemd.run="/bin/sh -c 'echo ready >/dev/hvc0'" quiet`,
			want:  `console=hvc0 rdinit=/init panic=-1 systemd.run="/bin/sh -c 'echo ready >/dev/hvc0'" quiet`,
		},
		{
			name:  "identical required arguments are deduplicated",
			extra: "panic=-1 console=hvc0",
			want:  requiredCmdline,
		},
		{
			name:  "quoted identical required argument is deduplicated",
			extra: `"panic=-1"`,
			want:  requiredCmdline,
		},
		{
			name:    "console conflict",
			extra:   "console=ttyS0",
			wantErr: true,
		},
		{
			name:    "quoted console conflict",
			extra:   `"console=ttyS0"`,
			wantErr: true,
		},
		{
			name:    "rdinit conflict",
			extra:   "rdinit=/bin/sh",
			wantErr: true,
		},
		{
			name:    "unterminated quote",
			extra:   `systemd.run="/bin/sh`,
			wantErr: true,
		},
		{
			name:    "trailing escape",
			extra:   `quiet\`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := BuildCmdline(tt.extra)
			if (err != nil) != tt.wantErr {
				t.Fatalf("BuildCmdline(%q) error = %v, wantErr %t", tt.extra, err, tt.wantErr)
			}

			if got != tt.want {
				t.Errorf("BuildCmdline(%q) = %q, want %q", tt.extra, got, tt.want)
			}
		})
	}
}
