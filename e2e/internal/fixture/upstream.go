package fixture

import (
	"os"
	"runtime"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// UpstreamImage republishes a pinned architecture-specific image through the test registry.
func UpstreamImage(t *testing.T, variable string, configure func(*v1.Config)) (string, func()) {
	t.Helper()

	value := os.Getenv(variable)
	if value == "" {
		t.Fatalf("missing fixture input %s; run with mise exec", variable)
	}

	ref, err := name.ParseReference(value)
	if err != nil {
		t.Fatal(err)
	}

	image, err := remote.Image(
		ref,
		remote.WithContext(t.Context()),
		remote.WithPlatform(
			v1.Platform{
				OS:           "linux",
				Architecture: runtime.GOARCH,
				OSVersion:    "",
				OSFeatures:   nil,
				Variant:      "",
				Features:     nil,
			},
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	configure(&config.Config)

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	return publishImage(t, image)
}

// ConfiguredWorkloadImage creates a shell-less static image with explicit process metadata.
func ConfiguredWorkloadImage(t *testing.T, configure func(*v1.Config)) (string, func()) {
	t.Helper()
	image := workloadImage(t)

	config, err := image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}

	configure(&config.Config)

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		t.Fatal(err)
	}

	return publishImage(t, image)
}
