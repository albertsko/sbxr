package agent

import (
	"crypto/sha256"
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestImageUnitBaseline(t *testing.T) {
	t.Parallel()

	const (
		name     = "work.socket"
		fragment = "/usr/lib/systemd/system/" + name
		dropIn   = "/etc/systemd/system/socket.d/defaults.conf"
		body     = "[Socket]\n# /etc/systemd/system/work.socket.d/not-a-file.conf\nListenStream=42\n"
		override = "[Socket]\nAccept=no"
	)

	image := fstest.MapFS{
		fragment[1:]: {Data: []byte(body)},
		dropIn[1:]:   {Data: []byte(override)},
	}

	baseline, err := imageBaseline(t.Context(), image, []string{"/etc/systemd/system", "/usr/lib/systemd/system"})
	if err != nil {
		t.Fatal(err)
	}

	want, ok := baseline[name]
	if !ok {
		t.Fatal("image definition not recognized")
	}

	for _, tc := range []struct {
		label, fragment, dropIn, override string
		stock                             bool
	}{
		{"pristine", fragment, dropIn, override, true},
		{"preexisting edit", fragment, dropIn, "[Socket]\nAccept=yes", false},
		{"whiteout", fragment, "", "", false},
		{"run override", fragment, "/run/systemd/system/work.socket.d/custom.conf", override, false},
		{"new fragment", "/etc/systemd/system/work.socket", dropIn, override, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			got, err := unitDigest(map[string]string{
				"Id":              name,
				transientProperty: "no",
				"FragmentPath":    tc.fragment,
				"SourcePath":      "",
				dropInProperty:    tc.dropIn,
			}, func(file string) ([sha256.Size]byte, error) {
				if file == tc.fragment {
					return sha256.Sum256([]byte(body)), nil
				}

				return sha256.Sum256([]byte(tc.override)), nil
			})
			if err != nil || (got == want) != tc.stock {
				t.Fatalf("matches image = %t, want %t (err=%v)", got == want, tc.stock, err)
			}
		})
	}

	if _, ok := baseline["custom.socket"]; ok {
		t.Fatal("image fragment accepted for unrelated unit")
	}
}

func TestImageUnitAmbiguity(t *testing.T) {
	t.Parallel()

	const name = "my-work.service"
	for _, tc := range []struct {
		label string
		files fstest.MapFS
	}{
		{"masked fragment", fstest.MapFS{"etc/" + name: {Mode: fs.ModeSymlink, Data: []byte("/dev/null")}}},
		{"ambiguous precedence", fstest.MapFS{
			"etc/my-.service.d/one.conf":     {Data: []byte("prefix")},
			"usr/my-work.service.d/one.conf": {Data: []byte("name")},
		}},
		{"alias drop-in", fstest.MapFS{
			"usr/alias.service":            {Mode: fs.ModeSymlink, Data: []byte(name)},
			"etc/alias.service.d/one.conf": {Data: []byte("alias")},
		}},
		{"masked drop-in", fstest.MapFS{"etc/service.d/one.conf": {Mode: fs.ModeSymlink, Data: []byte("/dev/null")}}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			tc.files["usr/"+name] = &fstest.MapFile{Data: []byte("unit")}

			baseline, err := imageBaseline(t.Context(), tc.files, []string{"/etc", "/usr"})
			if err != nil {
				t.Fatal(err)
			}

			if _, trusted := baseline[name]; trusted {
				t.Fatal("ambiguous definition trusted")
			}
		})
	}
}

func TestImageUnitLookupOrder(t *testing.T) {
	t.Parallel()

	const name = "my-work-item.service"

	image := fstest.MapFS{
		"etc/" + name:                    {Data: []byte("first")},
		"usr/" + name:                    {Data: []byte("shadowed")},
		"etc/my-work-.service.d/30.conf": {Data: []byte("prefix")},
		"usr/my-.service.d/10.conf":      {Data: []byte("short prefix")},
		"usr/service.d/20.conf":          {Data: []byte("type")},
	}

	baseline, err := imageBaseline(t.Context(), image, []string{"/etc", "/usr"})
	if err != nil {
		t.Fatal(err)
	}

	want, err := unitDigest(map[string]string{
		"Id": name, transientProperty: "no", "FragmentPath": "/etc/" + name, "SourcePath": "",
		dropInProperty: "/usr/my-.service.d/10.conf /usr/service.d/20.conf /etc/my-work-.service.d/30.conf",
	}, func(file string) ([sha256.Size]byte, error) { return sha256.Sum256(image[file[1:]].Data), nil })
	if err != nil || baseline[name] != want {
		t.Fatalf("wrong image fragment or drop-in order: %v", err)
	}
}
