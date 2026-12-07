package boot

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestDataAction(t *testing.T) {
	t.Parallel()

	const (
		mib   = 1 << 20
		check = "check"
	)
	for _, tt := range []struct {
		name   string
		length int
		size   int64
		permit bool
		damage int
		ext    bool
		want   string
	}{
		{"no permission", 2*mib + 512, 2*mib + 512, false, -1, false, ""},
		{"blank", 2*mib + 512, 2*mib + 512, true, -1, false, "format"},
		{"exact boundary", 2 * mib, 2 * mib, true, -1, false, "format"},
		{"below boundary", 2*mib - 512, 2*mib - 512, true, -1, false, ""},
		{"negative size", 2 * mib, -1, true, -1, false, ""},
		{"zero size", 2 * mib, 0, true, -1, false, ""},
		{"short magic", 1081, 2 * mib, true, -1, false, ""},
		{"short first window", mib - 1, 2 * mib, true, -1, false, ""},
		{"short last window", 2 * mib, 2*mib + 512, true, -1, false, ""},
		{"first byte damage", 2 * mib, 2 * mib, true, 0, false, ""},
		{"first window end damage", 2 * mib, 2 * mib, true, mib - 1, false, ""},
		{"actual last byte damage", 2*mib + 512, 2*mib + 512, true, 2*mib + 511, false, ""},
		{"last window start damage", 3*mib + 512, 3*mib + 512, true, 2*mib + 512, false, ""},
		{"ext with permission", 2 * mib, 2 * mib, true, 0, true, check},
		{"ext without permission", 2 * mib, 2 * mib, false, 0, true, check},
		{"ext below format size", 1082, 1082, false, -1, true, check},
		{"magic at wrong offset", 2 * mib, 2 * mib, true, 1082, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			disk := make([]byte, tt.length)
			if tt.damage >= 0 {
				disk[tt.damage] = 1
			}

			if tt.ext {
				disk[1080], disk[1081] = 0x53, 0xef
			}

			got, err := dataAction(bytes.NewReader(disk), tt.size, tt.permit)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("dataAction = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

type failedDiskRead struct{}

func (failedDiskRead) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), io.ErrUnexpectedEOF
}

func TestDataActionRejectsReadError(t *testing.T) {
	t.Parallel()

	action, err := dataAction(failedDiskRead{}, 2<<20, true)
	if action != "" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("dataAction = %q, %v", action, err)
	}
}

func TestFindDisks(t *testing.T) {
	t.Parallel()

	const (
		root     = "sbxr-root"
		data     = "sbxr-data"
		rootLine = root + "\n"
		dataLine = data + "\n"
	)

	for _, tt := range []struct {
		name       string
		serials    []string
		rootSerial string
		dataSerial string
		wantRoot   string
		wantData   string
		missing    bool
	}{
		{"swapped order", []string{dataLine, rootLine, "other\n"}, root, data, "vdb", "vda", false},
		{"absent", nil, root, data, "", "", true},
		{"missing data", []string{rootLine}, root, data, "", "", true},
		{"space-prefixed data", []string{rootLine, " sbxr-data\n"}, root, data, "", "", true},
		{"missing root", []string{dataLine}, root, data, "", "", true},
		{"duplicate root", []string{rootLine, rootLine, dataLine}, root, data, "", "", false},
		{"duplicate data", []string{dataLine, dataLine, rootLine}, root, data, "", "", false},
		{"duplicate before missing", []string{rootLine, rootLine}, root, data, "", "", false},
		{"identical serials", []string{rootLine}, root, root, "", "", false},
		{"empty serial", nil, "", data, "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			for i, serial := range tt.serials {
				device := filepath.Join(dir, "vd"+string(rune('a'+i)))
				if err := os.Mkdir(device, 0o755); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(device, "serial"), []byte(serial), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if err := os.Mkdir(filepath.Join(dir, "loop0"), 0o755); err != nil {
				t.Fatal(err)
			}

			root, data, err := findDisks(dir, tt.rootSerial, tt.dataSerial)
			if root != tt.wantRoot || data != tt.wantData || (err != nil) != (tt.wantRoot == "") {
				t.Fatalf("findDisks = %q, %q, %v", root, data, err)
			}

			if errors.Is(err, errDisksMissing) != tt.missing {
				t.Fatalf("missing-device classification: %v", err)
			}
		})
	}
}

func TestFindDisksReadError(t *testing.T) {
	t.Parallel()

	root, data, err := findDisks(filepath.Join(t.TempDir(), "absent"), "root", "data")
	if root != "" || data != "" || err == nil || errors.Is(err, errDisksMissing) {
		t.Fatalf("findDisks = %q, %q, %v", root, data, err)
	}
}

func TestSectorsToBytes(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		sectors string
		want    int64
	}{
		{"4096\n", 2097152},
		{"4097", 2097664},
		{"18014398509481983", 9223372036854775296},
		{"18014398509481984", 0},
		{"9223372036854775808", 0},
		{"-1", 0},
		{"0", 0},
		{"", 0},
		{"garbage", 0},
		{"1.5", 0},
		{"+4096", 0},
	} {
		t.Run(tt.sectors, func(t *testing.T) {
			t.Parallel()

			got, err := sectorsToBytes(tt.sectors)
			if got != tt.want || (err != nil) != (tt.want == 0) {
				t.Fatalf("sectorsToBytes = %d, %v; want %d", got, err, tt.want)
			}
		})
	}
}

func TestCheckStatus(t *testing.T) {
	t.Parallel()

	for _, code := range []int{0, 1, 2, 3, 4, 8, 12, 16, 32, 128, -1} {
		if err := checkStatus(code); (err != nil) != (code < 0 || code > 3) {
			t.Errorf("checkStatus(%d) = %v", code, err)
		}
	}
}

func TestBootMode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		line, want string
		bad        bool
	}{
		{"", "normal", false},
		{"sbxr.mode=install", "install", false},
		{"sbxr.mode=normal", "normal", false},
		{"sbxr.mode=", "", true},
		{"sbxr.mode=unknown", "", true},
		{"sbxr.mode=install sbxr.mode=install", "", true},
		{"sbxr.mode=normal sbxr.mode=install", "", true},
		{"sbxr.mode", "", true},
	} {
		got, err := bootMode(tc.line)
		if got != tc.want || (err != nil) != tc.bad {
			t.Fatalf("mode(%q) = %q, %v", tc.line, got, err)
		}
	}
}
