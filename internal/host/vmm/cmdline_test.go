package vmm

import "testing"

const requiredCmdline = "console=hvc0 rdinit=/init panic=-1"

func TestBuildCmdlineArm64(t *testing.T) {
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

			got, err := buildCmdline(tt.extra, "arm64")
			if (err != nil) != tt.wantErr {
				t.Fatalf("buildCmdline(%q, arm64) error = %v, wantErr %t", tt.extra, err, tt.wantErr)
			}

			if got != tt.want {
				t.Errorf("buildCmdline(%q, arm64) = %q, want %q", tt.extra, got, tt.want)
			}
		})
	}
}

func TestBuildCmdlineAMD64(t *testing.T) {
	t.Parallel()

	const required = requiredCmdline + " reboot=k"

	tests := []struct {
		name    string
		extra   string
		want    string
		wantErr bool
	}{
		{
			name: "required only",
			want: required,
		},
		{
			name:  "identical reboot argument is deduplicated",
			extra: "reboot=k",
			want:  required,
		},
		{
			name:    "reboot conflict",
			extra:   "reboot=acpi",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := buildCmdline(tt.extra, "amd64")
			if (err != nil) != tt.wantErr {
				t.Fatalf("buildCmdline(%q, amd64) error = %v, wantErr %t", tt.extra, err, tt.wantErr)
			}

			if got != tt.want {
				t.Errorf("buildCmdline(%q, amd64) = %q, want %q", tt.extra, got, tt.want)
			}
		})
	}
}
