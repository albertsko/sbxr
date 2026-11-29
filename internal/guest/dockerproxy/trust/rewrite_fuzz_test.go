package trust

import (
	"encoding/json/v2"
	"testing"
)

func FuzzRewriteContainerCreate(f *testing.F) {
	f.Add(
		`{
			"Image":"example:latest",
			"Env":["SSL_CERT_FILE="],
			"HostConfig":{"PortBindings":{"443/tcp":[{"HostPort":"8443"}]}},
			"FutureNumber":900719925474099312345
		}`,
		"IMAGE_EMPTY=",
		true,
	)
	f.Add(
		`{"Image":"example","Labels":{"dev.sbxr.ca-trust":"off"},"Future":{"enabled":true}}`,
		"NODE_EXTRA_CA_CERTS=/image.pem",
		true,
	)
	f.Add(
		`{"Image":"example","HostConfig":{"Binds":["data:/run/sbxr"]}}`,
		"",
		true,
	)
	f.Add(`{`, "", false)

	f.Fuzz(func(t *testing.T, body, imageEnvironment string, defaultInject bool) {
		document, err := decodeCreateDocument([]byte(body))
		if err != nil {
			return
		}

		document.pinImage("sha256:fuzz")

		inject, err := document.injectEnabled(defaultInject)
		if err != nil {
			return
		}

		if inject {
			imageEnv := []string(nil)
			if imageEnvironment != "" {
				imageEnv = []string{imageEnvironment}
			}

			if _, err := document.injectTrust("/var/lib/sbxr/fuzz", imageEnv, 1); err != nil {
				return
			}
		}

		rewritten, err := document.marshal()
		if err != nil {
			t.Fatal(err)
		}

		var root rawObject
		if err := json.Unmarshal(rewritten, &root); err != nil {
			t.Fatalf("decode rewritten request: %v", err)
		}

		image, err := requiredString(root, "Image")
		if err != nil {
			t.Fatal(err)
		}

		if image != "sha256:fuzz" {
			t.Fatalf("rewritten image = %q, want immutable ID", image)
		}
	})
}
