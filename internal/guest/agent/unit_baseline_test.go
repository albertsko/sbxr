package agent

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/albertsko/sbxr/internal/guest/bootfiles"
)

func TestPristineUnitBaseline(t *testing.T) {
	t.Parallel()

	const (
		vendor = "/usr/lib/systemd/system/docker.service"
		dropIn = "/run/systemd/system/docker.service.d/sbxr.conf"
		docker = "docker.service"
	)

	image := fstest.MapFS{
		vendor[1:]:                             {Data: []byte("[Service]\nExecStart=/usr/bin/dockerd\n")},
		dropIn[1:]:                             {Data: []byte("poison")},
		"run/systemd/system/live-only.service": {Data: []byte("[Service]\nExecStart=/bin/true\n")},
		"usr/lib/systemd/system/docker-alias.service": {Mode: fs.ModeSymlink, Data: []byte("docker.service")},
	}
	pristine := pristineUnitFS(image)

	baseline, err := imageBaseline(t.Context(), pristine,
		[]string{"/etc/systemd/system", "/run/systemd/system", "/usr/lib/systemd/system"})
	if err != nil {
		t.Fatal(err)
	}

	hostDropIn, err := fs.ReadFile(bootfiles.Files, dropIn[1:])
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, fragment, drops string
		body, override        []byte
		stock                 bool
	}{
		{docker, vendor, dropIn, image[vendor[1:]].Data, hostDropIn, true},
		{docker, vendor, dropIn, image[vendor[1:]].Data, []byte("poison"), false},
		{docker, "/etc/systemd/system/docker.service", dropIn, image[vendor[1:]].Data, hostDropIn, false},
		{
			docker, vendor, dropIn + " /etc/systemd/system/docker.service.d/extra.conf",
			image[vendor[1:]].Data, hostDropIn, false,
		},
		{docker, "/dev/null", "", nil, nil, false},
	} {
		got, err := unitDigest(map[string]string{
			"Id": tc.name, transientProperty: "no", fragmentProperty: tc.fragment,
			sourceProperty: "", dropInProperty: tc.drops,
		}, func(file string) ([sha256.Size]byte, error) {
			if file == tc.fragment {
				return sha256.Sum256(tc.body), nil
			}

			return sha256.Sum256(tc.override), nil
		})
		if err != nil || (got == baseline[tc.name]) != tc.stock {
			t.Errorf("%s %s: stock = %t, want %t; %v", tc.fragment, tc.drops, got == baseline[tc.name], tc.stock, err)
		}
	}

	for _, name := range []string{"sbxr-guest.service", "sbxr-docker-proxy.service"} {
		file := "/run/systemd/system/" + name

		body, err := fs.ReadFile(bootfiles.Files, file[1:])
		if err != nil {
			t.Fatal(err)
		}

		want, err := unitDigest(map[string]string{
			"Id": name, transientProperty: "no", fragmentProperty: file, sourceProperty: "", dropInProperty: "",
		}, func(string) ([sha256.Size]byte, error) { return sha256.Sum256(body), nil })
		if err != nil || baseline[name] != want {
			t.Errorf("%s: wrong pristine identity: %v", name, err)
		}
	}

	for _, name := range []string{"live-only.service", "docker-alias.service"} {
		if _, ok := baseline[name]; ok {
			t.Errorf("%s acquired a trusted digest", name)
		}
	}

	if _, err := fs.Stat(pristine, "run/systemd/system/live-only.service"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("live-only path leaked: %v", err)
	}

	if _, err := fs.ReadLink(pristine, "run/systemd/system/live-only.service"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("live-only readlink: %v", err)
	}

	if _, err := fs.Lstat(pristine, "run/systemd/system/live-only.service"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("live-only lstat: %v", err)
	}

	target, err := fs.ReadLink(pristine, "usr/lib/systemd/system/docker-alias.service")
	if err != nil || target != "docker.service" {
		t.Fatalf("vendor alias = %q, %v", target, err)
	}

	info, err := fs.Lstat(pristine, "usr/lib/systemd/system/docker-alias.service")
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("vendor alias lstat = %v, %v", info, err)
	}
}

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

			baseline, err := imageBaseline(t.Context(), pristineUnitFS(tc.files), []string{"/etc", "/usr"})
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
