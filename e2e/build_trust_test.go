package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	curlRepository     = "curlimages/curl"
	nodeRepository     = "library/node"
	pythonRepository   = "library/python"
	buildkitRepository = "moby/buildkit"
	passthroughName    = "passthrough.e2e.sbxr.test"
)

var requestWheels = []string{
	"requests-2.32.5-py3-none-any.whl",
	"certifi-2025.11.12-py3-none-any.whl",
	"idna-3.11-py3-none-any.whl",
	"urllib3-2.5.0-py3-none-any.whl",
	"charset_normalizer-3.4.4-py3-none-any.whl",
}

type buildTrustBuilder struct {
	name    string
	builder string
}

func runBuildTrustGate(t *testing.T) {
	t.Helper()

	host := e2eSuite.primaryHost
	contextDirectory := t.TempDir()
	credentialPath := filepath.Join(e2eSuite.root, "build-credential")
	caBundlePath := filepath.Join(e2eSuite.root, "buildkit-ca.pem")
	secret := randomCredentialSecret(t)

	writeCredentialSource(t, credentialPath, secret)
	addCredential(t, host, credentialPath, "0")
	egressRule(t, "allow", host, passthroughName)
	egressRule(t, "allow", host, liveName)
	t.Cleanup(func() {
		egressRuleCleanup(t, "remove", host, liveName)
		egressRuleCleanup(t, "remove", host, passthroughName)
		removeCredentialCleanup(t, host)
		e2eSuite.testNetwork.ExpectHTTPSCredential("", "")
	})

	e2eSuite.testNetwork.ExpectHTTPSCredential(
		e2eCredentialHeader,
		"Bearer "+secret,
	)
	e2eSuite.cli(
		t,
		"ca",
		"export",
		host,
		"--output",
		caBundlePath,
		"--json",
	)

	caBundle, err := os.ReadFile(caBundlePath)
	if err != nil {
		t.Fatal(err)
	}

	hostCAPEM, hostCADER := hostCAFromBundle(t, caBundle)
	writeBuildTrustContext(t, contextDirectory)

	configPath := filepath.Join(contextDirectory, "buildkitd.toml")

	config := fmt.Sprintf(`[registry."docker.io"]
  mirrors = [%q]

[registry.%q]
  http = true
`, e2eSuite.registryAddr, e2eSuite.registryAddr)
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	builderName := "sbxr-e2e-buildkit-" + strconv.Itoa(os.Getpid())
	e2eSuite.docker(
		t,
		host,
		"buildx",
		"create",
		"--name",
		builderName,
		"--driver",
		"docker-container",
		"--driver-opt",
		"image="+e2eSuite.images[buildkitRepository],
		"--buildkitd-config",
		configPath,
	)
	t.Cleanup(func() {
		removeBuildxBuilder(t, host, builderName)
	})

	builders := []buildTrustBuilder{
		{name: "embedded", builder: ""},
		{name: "docker-container", builder: builderName},
	}
	for _, builder := range builders {
		if !t.Run(builder.name, func(t *testing.T) {
			runBuildTrustBuilder(
				t,
				host,
				contextDirectory,
				caBundlePath,
				hostCAPEM,
				hostCADER,
				secret,
				builder,
			)
		}) {
			t.FailNow()
		}
	}

	scanCredentialSurfaces(t, host, secret)
}

func writeBuildTrustContext(t *testing.T, directory string) {
	t.Helper()

	files := map[string][]byte{
		"Dockerfile":      []byte(buildTrustDockerfile()),
		"upstream-ca.pem": e2eSuite.testNetwork.CAPEM,
		"node-check.js": []byte(`const https = require("https");
https.get(process.argv[2], (response) => {
  let body = "";
  response.on("data", (chunk) => { body += chunk; });
  response.on("end", () => {
    if (response.statusCode !== 200 || !body.includes("sbxr-e2e-https-ok")) process.exit(1);
  });
}).on("error", (error) => {
  console.error(error.message);
  process.exit(1);
});
`),
		"requests-check.py": []byte(`import sys
import requests

response = requests.get(sys.argv[1], timeout=10)
response.raise_for_status()
if "sbxr-e2e-https-ok" not in response.text:
    raise SystemExit(1)
`),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(directory, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	wheelDirectory := filepath.Join(directory, "wheels")
	if err := os.Mkdir(wheelDirectory, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range requestWheels {
		content, err := os.ReadFile(filepath.Join(e2eSuite.imageCache, "wheels", name))
		if err != nil {
			t.Fatalf("read pinned Python wheel %s: %v", name, err)
		}

		if err := os.WriteFile(filepath.Join(wheelDirectory, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func buildTrustDockerfile() string {
	return fmt.Sprintf(`FROM %s AS curl-client
USER root
COPY upstream-ca.pem /tmp/upstream-ca.pem
RUN curl --fail --silent --show-error --max-time 10 --cacert /tmp/upstream-ca.pem https://%s/ >/tmp/passthrough
RUN ! curl --fail --silent --show-error --max-time 10 --cacert /tmp/upstream-ca.pem https://%s/
RUN --mount=type=secret,id=sbxr-ca,required=true \
    cat /tmp/upstream-ca.pem /run/secrets/sbxr-ca >/tmp/combined.pem && \
    curl --fail --silent --show-error --max-time 10 --cacert /tmp/combined.pem https://%s/ >/tmp/intercepted && \
    grep -q sbxr-e2e-https-ok /tmp/intercepted && \
    rm -f /tmp/combined.pem && \
    printf 'curl-ok\n' >/tmp/curl-proof
RUN test ! -e /run/secrets/sbxr-ca && test ! -e /tmp/combined.pem

FROM %s AS node-client
USER root
COPY upstream-ca.pem /tmp/upstream-ca.pem
COPY node-check.js /tmp/node-check.js
RUN NODE_EXTRA_CA_CERTS=/tmp/upstream-ca.pem node /tmp/node-check.js https://%s/
RUN ! NODE_EXTRA_CA_CERTS=/tmp/upstream-ca.pem node /tmp/node-check.js https://%s/
RUN --mount=type=secret,id=sbxr-ca,required=true \
    cat /tmp/upstream-ca.pem /run/secrets/sbxr-ca >/tmp/combined.pem && \
    NODE_EXTRA_CA_CERTS=/tmp/combined.pem node /tmp/node-check.js https://%s/ && \
    rm -f /tmp/combined.pem && \
    printf 'node-ok\n' >/tmp/node-proof
RUN test ! -e /run/secrets/sbxr-ca && test ! -e /tmp/combined.pem

FROM %s AS python-client
COPY wheels /tmp/wheels
RUN pip install --no-index --no-cache-dir --find-links=/tmp/wheels requests==2.32.5 && rm -rf /tmp/wheels
COPY upstream-ca.pem /tmp/upstream-ca.pem
COPY requests-check.py /tmp/requests-check.py
RUN REQUESTS_CA_BUNDLE=/tmp/upstream-ca.pem python /tmp/requests-check.py https://%s/
RUN ! REQUESTS_CA_BUNDLE=/tmp/upstream-ca.pem python /tmp/requests-check.py https://%s/
RUN --mount=type=secret,id=sbxr-ca,required=true \
    cat /tmp/upstream-ca.pem /run/secrets/sbxr-ca >/tmp/combined.pem && \
    REQUESTS_CA_BUNDLE=/tmp/combined.pem python /tmp/requests-check.py https://%s/ && \
    rm -f /tmp/combined.pem && \
    printf 'python-ok\n' >/tmp/python-proof
RUN test ! -e /run/secrets/sbxr-ca && test ! -e /tmp/combined.pem

FROM %s
COPY --from=curl-client /tmp/curl-proof /proof/curl
COPY --from=node-client /tmp/node-proof /proof/node
COPY --from=python-client /tmp/python-proof /proof/python
`,
		e2eSuite.images[curlRepository],
		passthroughName,
		liveName,
		liveName,
		e2eSuite.images[nodeRepository],
		passthroughName,
		liveName,
		liveName,
		e2eSuite.images[pythonRepository],
		passthroughName,
		liveName,
		liveName,
		e2eSuite.images[busyboxRepository],
	)
}

func runBuildTrustBuilder(
	t *testing.T,
	host string,
	contextDirectory string,
	caBundlePath string,
	hostCAPEM []byte,
	hostCADER []byte,
	secret string,
	builder buildTrustBuilder,
) {
	t.Helper()

	tag := "sbxr-e2e-build-trust-" + strings.ReplaceAll(builder.name, "-", "") + ":" + strconv.Itoa(os.Getpid())
	metadataPath := filepath.Join(t.TempDir(), "metadata.json")
	archivePath := filepath.Join(t.TempDir(), "image.tar")

	t.Cleanup(func() {
		e2eSuite.dockerCleanup(t, host, "image", "rm", "--force", tag)
	})

	e2eSuite.testNetwork.ClearHTTPSRequests()

	arguments := []string{
		"buildx",
		"build",
		"--progress=plain",
		"--no-cache",
		"--provenance=mode=max",
		"--metadata-file",
		metadataPath,
		"--secret",
		"id=sbxr-ca,src=" + caBundlePath,
		"--tag",
		tag,
		"--load",
	}
	if builder.builder != "" {
		arguments = append(arguments, "--builder", builder.builder)
	}

	arguments = append(arguments, contextDirectory)

	e2eSuite.docker(t, host, arguments...)
	assertBuildTrustObservations(t)

	result := e2eSuite.docker(
		t,
		host,
		"run",
		"--rm",
		"--pull=never",
		tag,
		"cat",
		"/proof/curl",
		"/proof/node",
		"/proof/python",
	)
	if got := strings.Fields(result.stdout); !slicesEqual(got, []string{"curl-ok", "node-ok", "python-ok"}) {
		t.Fatalf("build proof = %q", result.stdout)
	}

	e2eSuite.docker(t, host, "image", "save", "--output", archivePath, tag)
	assertBuildMetadata(t, metadataPath, hostCAPEM, hostCADER, []byte(secret))
	assertDockerArchiveHasNoCA(t, archivePath, hostCAPEM, hostCADER, []byte(secret))
}

func assertBuildTrustObservations(t *testing.T) {
	t.Helper()

	matched := 0
	withoutCredential := 0

	for range 6 {
		observation := credentialObservation(t)
		switch {
		case observation.CredentialMatches:
			matched++
		case !observation.CredentialPresent:
			withoutCredential++
		default:
			t.Fatalf("build request had an unexpected credential observation: %+v", observation)
		}
	}

	if matched != 3 || withoutCredential != 3 {
		t.Fatalf(
			"build requests: credential matches = %d, passthrough without credential = %d",
			matched,
			withoutCredential,
		)
	}
}

func hostCAFromBundle(t *testing.T, bundle []byte) ([]byte, []byte) {
	t.Helper()

	rest := bundle
	for len(rest) != 0 {
		block, remaining := pem.Decode(rest)
		if block == nil {
			t.Fatal("CA export contains non-PEM data")
		}

		rest = remaining

		if block.Type != "CERTIFICATE" {
			continue
		}

		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}

		if strings.HasPrefix(certificate.Subject.CommonName, "sbxr host VM ") {
			return pem.EncodeToMemory(block), bytes.Clone(block.Bytes)
		}
	}

	t.Fatal("CA export contains no host VM certificate")

	return nil, nil
}

func assertBuildMetadata(
	t *testing.T,
	path string,
	hostCAPEM []byte,
	hostCADER []byte,
	extraPatterns ...[]byte,
) {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var metadata map[string]any
	if err := json.Unmarshal(data, &metadata); err != nil {
		t.Fatalf("decode build metadata: %v", err)
	}

	if _, ok := metadata["buildx.build.provenance"]; !ok {
		t.Fatalf("build metadata has no provenance: %s", data)
	}

	patterns := append(caPatterns(hostCAPEM, hostCADER), extraPatterns...)
	requireNoPatterns(t, "build provenance", bytes.NewReader(data), patterns)
}

func assertDockerArchiveHasNoCA(
	t *testing.T,
	path string,
	hostCAPEM []byte,
	hostCADER []byte,
	extraPatterns ...[]byte,
) {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	patterns := append(caPatterns(hostCAPEM, hostCADER), extraPatterns...)
	reader := tar.NewReader(file)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return
		}

		if err != nil {
			t.Fatal(err)
		}

		if !header.FileInfo().Mode().IsRegular() {
			continue
		}

		content := io.LimitReader(reader, header.Size)
		if strings.HasSuffix(header.Name, "/layer.tar") {
			assertTarHasNoPatterns(t, header.Name, tar.NewReader(content), patterns)
			continue
		}

		requireNoPatterns(t, "build image "+header.Name, content, patterns)
	}
}

func assertTarHasNoPatterns(
	t *testing.T,
	name string,
	reader *tar.Reader,
	patterns [][]byte,
) {
	t.Helper()

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return
		}

		if err != nil {
			t.Fatal(err)
		}

		if !header.FileInfo().Mode().IsRegular() {
			continue
		}

		requireNoPatterns(
			t,
			"build layer "+name+":"+header.Name,
			io.LimitReader(reader, header.Size),
			patterns,
		)
	}
}

func caPatterns(hostCAPEM, hostCADER []byte) [][]byte {
	return [][]byte{
		hostCAPEM,
		hostCADER,
		[]byte(base64.StdEncoding.EncodeToString(hostCAPEM)),
		[]byte(base64.StdEncoding.EncodeToString(hostCADER)),
		[]byte(strings.ReplaceAll(string(hostCAPEM), "\n", `\n`)),
	}
}

func requireNoPatterns(
	t *testing.T,
	name string,
	reader io.Reader,
	patterns [][]byte,
) {
	t.Helper()

	maxPattern := 0
	for _, pattern := range patterns {
		maxPattern = max(maxPattern, len(pattern))
	}

	buffer := make([]byte, 64*1024+maxPattern)
	carry := 0

	for {
		read, err := reader.Read(buffer[carry:])

		data := buffer[:carry+read]
		for _, pattern := range patterns {
			if bytes.Contains(data, pattern) {
				t.Fatalf("%s contains the host VM CA", name)
			}
		}

		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}

			return
		}

		carry = min(len(data), maxPattern-1)
		copy(buffer[:carry], data[len(data)-carry:])
	}
}

func removeBuildxBuilder(t *testing.T, host, name string) {
	t.Helper()

	_, err := e2eSuite.execute(
		context.Background(),
		cleanupTimeout,
		nil,
		"docker",
		dockerCommand(host, "buildx", "rm", "--force", name)...,
	)
	if err != nil {
		t.Errorf("remove buildx builder %s: %v", name, err)
	}
}

func slicesEqual(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}

	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}

	return true
}
