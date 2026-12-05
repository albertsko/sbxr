package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/registry"
	"github.com/albertsko/sbxr/e2e/internal/testnet"
	"github.com/google/go-containerregistry/pkg/crane"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

const (
	compileOnlyPattern    = "XXX_NONE"
	defaultCommandTimeout = 5 * time.Minute
	cleanupTimeout        = 30 * time.Second
	clientRepository      = "sbxr/e2e-client"
	clientTag             = "e2e"
	linuxOS               = "linux"
)

var (
	e2eSuite     *suite
	executedTest atomic.Int32
)

type suite struct {
	repoRoot         string
	artifactDir      string
	root             string
	binary           string
	env              []string
	hostIP           string
	registryAddr     string
	registryURL      string
	registry         *registry.Server
	testNetwork      *testnet.Network
	images           map[string]string
	hosts            []string
	removedHosts     map[string]bool
	initialized      bool
	systemdLink      string
	primaryHost      string
	secondaryHost    string
	commandTimeout   time.Duration
	commandRecordsMu sync.Mutex
	commandRecords   bytes.Buffer
}

type commandResult struct {
	stdout string
	stderr string
}

type imageLock struct {
	repository string
	tag        string
	digest     string
}

func TestMain(m *testing.M) {
	flag.Parse()

	if compileOnlyRun() {
		os.Exit(m.Run()) //nolint:forbidigo // TestMain must return the test process status.
	}

	var err error

	e2eSuite, err = newSuite()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2e setup: %v\n", err)

		os.Exit(1) //nolint:forbidigo // TestMain must fail when package setup fails.
	}

	code := m.Run()

	if executedTest.Load() == 0 {
		_, _ = fmt.Fprintln(os.Stderr, "e2e: test selection was empty")
		code = 1
	}

	if code != 0 {
		if err := e2eSuite.collectArtifacts(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "e2e artifact collection: %v\n", err)
		}
	}

	if err := e2eSuite.cleanup(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2e cleanup: %v\n", err)
		code = 1
	}

	os.Exit(code) //nolint:forbidigo // TestMain must return the combined test and cleanup status.
}

func compileOnlyRun() bool {
	runFlag := flag.Lookup("test.run")
	if runFlag == nil {
		return false
	}

	pattern := runFlag.Value.String()

	return pattern == compileOnlyPattern || pattern == "^$"
}

func newSuite() (*suite, error) {
	commandTimeout, err := commandTimeoutFromEnvironment()
	if err != nil {
		return nil, err
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		return nil, fmt.Errorf("resolve repository root: %w", err)
	}

	artifactDir := os.Getenv("SBXR_E2E_ARTIFACT_DIR")
	if artifactDir == "" {
		artifactDir = filepath.Join(repoRoot, "artifacts", "e2e")
	}

	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return nil, fmt.Errorf("create artifact directory: %w", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory for e2e root: %w", err)
	}

	root, err := os.MkdirTemp(home, ".sx-")
	if err != nil {
		return nil, fmt.Errorf("create short e2e root: %w", err)
	}

	if err := os.Chmod(root, 0o700); err != nil {
		return nil, fmt.Errorf("secure e2e root: %w", err)
	}

	s := &suite{
		repoRoot:       repoRoot,
		artifactDir:    artifactDir,
		root:           root,
		images:         make(map[string]string),
		removedHosts:   make(map[string]bool),
		primaryHost:    fmt.Sprintf("e2e-%x", os.Getpid()),
		secondaryHost:  fmt.Sprintf("e2e-%x-b", os.Getpid()),
		commandTimeout: commandTimeout,
	}
	s.hosts = []string{s.primaryHost, s.secondaryHost}

	ready := false
	defer func() {
		if ready {
			return
		}

		if s.registry != nil {
			_ = s.registry.Close(context.Background())
		}

		if s.testNetwork != nil {
			_ = s.testNetwork.Close(context.Background())
		}

		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		_ = s.cleanupHostTrust(ctx)
		_ = s.removeSystemdUnitLink(ctx)

		cancel()

		_ = makeTreeRemovable(s.root)
		_ = os.RemoveAll(s.root)
	}()

	if err := s.makeEnvironment(); err != nil {
		return nil, err
	}

	if err := s.locateBinary(); err != nil {
		return nil, err
	}

	if err := s.startRegistry(); err != nil {
		return nil, err
	}

	if err := s.startTestNetwork(); err != nil {
		return nil, err
	}

	if err := s.configureHostTrust(); err != nil {
		return nil, err
	}

	if err := s.preloadImages(); err != nil {
		return nil, err
	}

	if err := s.buildClientImage(); err != nil {
		return nil, err
	}

	if err := s.writeGlobalConfig(); err != nil {
		return nil, err
	}

	ready = true

	return s, nil
}

func commandTimeoutFromEnvironment() (time.Duration, error) {
	value := os.Getenv("SBXR_E2E_COMMAND_TIMEOUT")
	if value == "" {
		return defaultCommandTimeout, nil
	}

	timeout, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("parse SBXR_E2E_COMMAND_TIMEOUT %q: %w", value, err)
	}

	if timeout <= 0 {
		return 0, fmt.Errorf("SBXR_E2E_COMMAND_TIMEOUT must be positive, got %q", value)
	}

	return timeout, nil
}

func (s *suite) makeEnvironment() error {
	runtimeDir := filepath.Join(s.root, "r")
	if runtime.GOOS == linuxOS && os.Getenv("XDG_RUNTIME_DIR") != "" {
		runtimeDir = os.Getenv("XDG_RUNTIME_DIR")
	}

	directories := map[string]string{
		"HOME":            filepath.Join(s.root, "h"),
		"XDG_CONFIG_HOME": filepath.Join(s.root, "c"),
		"XDG_STATE_HOME":  filepath.Join(s.root, "s"),
		"XDG_CACHE_HOME":  filepath.Join(s.root, "k"),
		"XDG_RUNTIME_DIR": runtimeDir,
		"DOCKER_CONFIG":   filepath.Join(s.root, "d"),
	}
	for _, directory := range directories {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return fmt.Errorf("create isolated directory %s: %w", directory, err)
		}
	}

	if err := copyDockerPluginSearchPaths(directories["DOCKER_CONFIG"]); err != nil {
		return err
	}

	values := environmentMap(os.Environ())
	delete(values, "DOCKER_CONTEXT")
	delete(values, "DOCKER_HOST")
	delete(values, "SSL_CERT_DIR")
	delete(values, "SSL_CERT_FILE")

	maps.Copy(values, directories)

	values["CI"] = "1"
	values["BUILDX_METADATA_PROVENANCE"] = "max"
	values["NO_COLOR"] = "1"
	values["TERM"] = "dumb"
	s.env = sortedEnvironment(values)

	if err := s.configureSystemdUnitLink(); err != nil {
		return err
	}

	longestSocket := filepath.Join(directories["XDG_RUNTIME_DIR"], "sbxr", "hosts", s.secondaryHost, "docker.sock")
	if len(longestSocket)+1 > 104 {
		return fmt.Errorf(
			"isolated runtime socket path has %d bytes, limit is 104: %s",
			len(longestSocket)+1,
			longestSocket,
		)
	}

	return nil
}

func (s *suite) configureSystemdUnitLink() error {
	if runtime.GOOS != linuxOS {
		return nil
	}

	runtimeDir := environmentValue(s.env, "XDG_RUNTIME_DIR")

	_, err := os.Stat(filepath.Join(runtimeDir, "bus"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect native systemd user bus: %w", err)
	}

	unitDir := filepath.Join(runtimeDir, "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o700); err != nil {
		return fmt.Errorf("create systemd user runtime unit directory: %w", err)
	}

	s.systemdLink = filepath.Join(unitDir, "sbxr.service")
	unitPath := filepath.Join(environmentValue(s.env, "XDG_CONFIG_HOME"), "systemd", "user", "sbxr.service")

	if err := os.Symlink(unitPath, s.systemdLink); err != nil {
		return fmt.Errorf("link isolated systemd user unit into native runtime: %w", err)
	}

	return nil
}

func (s *suite) configureFixtureUnit(ctx context.Context) error {
	if runtime.GOOS == "darwin" {
		// launchd does not inherit the fixture CA from the CLI that installed the unit.
		return s.configureFixtureLaunchd(ctx)
	}

	wrapper := os.Getenv("SBXR_E2E_UNIT_WRAPPER")
	if wrapper == "" {
		return nil
	}

	if runtime.GOOS != linuxOS {
		return errors.New("SBXR_E2E_UNIT_WRAPPER requires Linux")
	}

	absolute, err := filepath.Abs(wrapper)
	if err != nil {
		return fmt.Errorf("make systemd unit wrapper path absolute: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return fmt.Errorf("resolve systemd unit wrapper: %w", err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("stat systemd unit wrapper: %w", err)
	}

	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return fmt.Errorf("systemd unit wrapper is not executable: %s", resolved)
	}

	unitPath := filepath.Join(environmentValue(s.env, "XDG_CONFIG_HOME"), "systemd", "user", "sbxr.service")

	content, err := os.ReadFile(unitPath)
	if err != nil {
		return fmt.Errorf("read systemd user unit: %w", err)
	}

	lines := strings.Split(string(content), "\n")
	execStart := -1

	for index, line := range lines {
		if !strings.HasPrefix(line, "ExecStart=") {
			continue
		}

		if execStart >= 0 {
			return fmt.Errorf("systemd user unit has multiple ExecStart directives: %s", unitPath)
		}

		execStart = index
	}

	if execStart < 0 {
		return fmt.Errorf("systemd user unit has no ExecStart directive: %s", unitPath)
	}

	lines[execStart] = "ExecStart=" + systemdCommandQuote(resolved) + " " +
		strings.TrimPrefix(lines[execStart], "ExecStart=")

	if err := os.WriteFile(unitPath, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return fmt.Errorf("write wrapped systemd user unit: %w", err)
	}

	for _, arguments := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "restart", "sbxr.service"},
	} {
		if _, err := executePlain(ctx, s.env, s.repoRoot, "systemctl", arguments...); err != nil {
			return fmt.Errorf("systemctl %s: %w", strings.Join(arguments, " "), err)
		}
	}

	return nil
}

func (s *suite) configureFixtureLaunchd(ctx context.Context) error {
	label := os.Getenv("SBXR_E2E_LABEL")
	if label == "" {
		return errors.New("missing private launchd fixture label")
	}

	domain := "gui/" + strconv.Itoa(os.Getuid())
	path := filepath.Join(environmentValue(s.env, "HOME"), "Library", "LaunchAgents", label+".plist")
	service := domain + "/" + label

	info, err := executePlain(ctx, s.env, s.repoRoot, "/bin/launchctl", "print", service)
	if err != nil || !strings.Contains(info.stdout, "program = "+s.binary+"\n") {
		return fmt.Errorf("cannot verify private daemon executable before configuring its fixture CA: %s", service)
	}

	for _, key := range []string{"SSL_CERT_FILE", "GODEBUG"} {
		value := environmentValue(s.env, key)
		if value == "" {
			return fmt.Errorf("missing fixture setting %s", key)
		}

		if _, err := executePlain(
			ctx,
			s.env,
			s.repoRoot,
			"/usr/bin/plutil",
			"-insert",
			"EnvironmentVariables."+key,
			"-string",
			value,
			path,
		); err != nil {
			return fmt.Errorf("configure fixture launchd %s: %w", key, err)
		}
	}

	if _, err := executePlain(ctx, s.env, s.repoRoot, "/bin/launchctl", "bootout", "--wait", service); err != nil {
		return fmt.Errorf("stop private daemon to load fixture CA: %w", err)
	}

	if _, err := executePlain(ctx, s.env, s.repoRoot, "/bin/launchctl", "bootstrap", domain, path); err != nil {
		return fmt.Errorf("start private daemon with fixture CA: %w", err)
	}

	return nil
}

func systemdCommandQuote(value string) string {
	escaped := strings.NewReplacer(
		`\`, `\\`,
		`"`, `\"`,
		`%`, `%%`,
	).Replace(value)

	return `"` + escaped + `"`
}

func (s *suite) removeSystemdUnitLink(ctx context.Context) error {
	if s.systemdLink == "" {
		return nil
	}

	if err := os.Remove(s.systemdLink); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove isolated systemd user runtime link: %w", err)
	}

	if _, err := executePlain(
		ctx,
		s.env,
		s.repoRoot,
		"systemctl",
		"--user",
		"daemon-reload",
	); err != nil {
		return fmt.Errorf("reload systemd user manager after removing isolated unit link: %w", err)
	}

	s.systemdLink = ""

	return nil
}

func copyDockerPluginSearchPaths(destination string) error {
	source := os.Getenv("DOCKER_CONFIG")
	if source == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve home directory for Docker CLI plugins: %w", err)
		}

		source = filepath.Join(home, ".docker")
	}

	data, err := os.ReadFile(filepath.Join(source, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read Docker CLI plugin configuration: %w", err)
	}

	var config struct {
		CLIPluginsExtraDirs []string `json:"cliPluginsExtraDirs"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("decode Docker CLI plugin configuration: %w", err)
	}

	if len(config.CLIPluginsExtraDirs) == 0 {
		return nil
	}

	data, err = json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode isolated Docker CLI plugin configuration: %w", err)
	}

	path := filepath.Join(destination, "config.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write isolated Docker CLI plugin configuration: %w", err)
	}

	return nil
}

func (s *suite) locateBinary() error {
	binary := os.Getenv("SBXR_E2E_BINARY")
	if binary == "" {
		binary = filepath.Join(s.repoRoot, "bin", "sbxr")
	}

	if !filepath.IsAbs(binary) {
		binary = filepath.Join(s.repoRoot, binary)
	}

	if _, err := os.Stat(binary); errors.Is(err, os.ErrNotExist) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
		defer cancel()

		cmd := exec.CommandContext(ctx, "mise", "run", "build")
		cmd.Dir = s.repoRoot
		cmd.Stdout = os.Stderr

		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build real sbxr binary: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("stat sbxr binary: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return fmt.Errorf("resolve sbxr binary: %w", err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("stat resolved sbxr binary: %w", err)
	}

	if info.Mode()&0o111 == 0 {
		return fmt.Errorf("sbxr binary is not executable: %s", resolved)
	}

	libexec := filepath.Clean(filepath.Join(filepath.Dir(resolved), "..", "libexec", "sbxr"))
	for _, name := range []string{"kernel", "initramfs.cpio", "root.ext4", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(libexec, name)); err != nil {
			return fmt.Errorf("release layout is incomplete, missing libexec/sbxr/%s: %w", name, err)
		}
	}

	s.binary = resolved

	return nil
}

func (s *suite) startRegistry() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostIP, err := testnet.PhysicalHostIP(ctx)
	if err != nil {
		return fmt.Errorf("resolve physical host address: %w", err)
	}

	listenConfig := net.ListenConfig{}

	listener, err := listenConfig.Listen(ctx, "tcp4", net.JoinHostPort("", "0"))
	if err != nil {
		return fmt.Errorf("listen for registry: %w", err)
	}

	s.hostIP = hostIP
	s.registryAddr = net.JoinHostPort(hostIP, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	s.registryURL = "http://" + s.registryAddr
	s.registry = registry.Start(listener)

	client := &http.Client{Timeout: 10 * time.Second}

	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.registryURL+"/v2/", nil)
	if err != nil {
		return fmt.Errorf("create registry readiness request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("reach registry on %s: %w", s.registryAddr, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("registry readiness returned %s", response.Status)
	}

	return nil
}

func (s *suite) startTestNetwork() error {
	network, err := testnet.StartSuite(context.Background(), s.hostIP)
	if err != nil {
		return fmt.Errorf("start test network: %w", err)
	}

	s.testNetwork = network

	return nil
}

func (s *suite) preloadImages() error {
	locks, err := readImageLocks(filepath.Join(s.repoRoot, "e2e", "images.lock"))
	if err != nil {
		return err
	}

	cache := os.Getenv("SBXR_E2E_IMAGE_CACHE")
	if cache == "" {
		userCache, cacheErr := os.UserCacheDir()
		if cacheErr != nil {
			return fmt.Errorf("resolve image cache: %w", cacheErr)
		}

		cache = filepath.Join(userCache, "sbxr", "e2e", "images", "linux-"+runtime.GOARCH)
	}

	for _, locked := range locks {
		archive := filepath.Join(cache, strings.TrimPrefix(locked.digest, "sha256:")+".tar")
		if err := verifyArchiveChecksum(archive); err != nil {
			return fmt.Errorf("verify cached image %s: %w", archive, err)
		}

		image, loadErr := crane.Load(archive)
		if loadErr != nil {
			return fmt.Errorf("load cached image %s: %w", archive, loadErr)
		}

		repository := strings.TrimPrefix(locked.repository, "docker.io/")
		destination := s.registryAddr + "/" + repository + ":" + locked.tag
		ctx, cancel := context.WithTimeout(context.Background(), s.commandTimeout)
		pushErr := crane.Push(image, destination, crane.Insecure, crane.WithContext(ctx))

		cancel()

		if pushErr != nil {
			return fmt.Errorf("preload %s from %s: %w", destination, archive, pushErr)
		}

		s.images[repository] = locked.repository + ":" + locked.tag
	}

	return nil
}

func (s *suite) buildLinuxBinary(parent context.Context, pkg, binaryPath, linkerFlags string) error {
	buildEnvironment := environmentMap(s.env)
	buildEnvironment["CGO_ENABLED"] = "0"
	buildEnvironment["GOARCH"] = runtime.GOARCH
	buildEnvironment["GOOS"] = linuxOS

	ctx, cancel := context.WithTimeout(parent, s.commandTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		"go",
		"-C",
		filepath.Join(s.repoRoot, "e2e"),
		"build",
		"-trimpath",
		"-ldflags="+linkerFlags,
		"-o",
		binaryPath,
		pkg,
	)
	cmd.Dir = s.repoRoot
	cmd.Env = sortedEnvironment(buildEnvironment)

	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	s.recordCommand(fmt.Sprintf("$ %s\n%s%s", strings.Join(cmd.Args, " "), stdout.String(), stderr.String()))

	if ctx.Err() != nil {
		return fmt.Errorf("build %s timed out: %w", pkg, ctx.Err())
	}

	if err != nil {
		return fmt.Errorf("build Linux %s: %w: %s", pkg, err, strings.TrimSpace(stderr.String()))
	}

	return nil
}

func (s *suite) buildClientImage() error {
	binaryPath := filepath.Join(s.root, "sbxr-e2e-client")
	if err := s.buildLinuxBinary(context.Background(), "./cmd/sbxr-e2e-client", binaryPath, "-s -w"); err != nil {
		return err
	}

	layerPath := filepath.Join(s.root, "e2e-client-layer.tar")
	if err := writeClientLayer(layerPath, binaryPath, s.testNetwork.CAPEM); err != nil {
		return err
	}

	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return os.Open(layerPath)
	}, tarball.WithCompressedCaching)
	if err != nil {
		return fmt.Errorf("create e2e client image layer: %w", err)
	}

	image, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		return fmt.Errorf("append e2e client image layer: %w", err)
	}

	config, err := image.ConfigFile()
	if err != nil {
		return fmt.Errorf("read e2e client image config: %w", err)
	}

	config.Architecture = runtime.GOARCH
	config.OS = linuxOS
	config.Config = v1.Config{
		Entrypoint: []string{"/sbxr-e2e-client"},
		User:       "0:0",
	}

	image, err = mutate.ConfigFile(image, config)
	if err != nil {
		return fmt.Errorf("set e2e client image config: %w", err)
	}

	destination := s.registryAddr + "/" + clientRepository + ":" + clientTag
	pushCtx, pushCancel := context.WithTimeout(context.Background(), s.commandTimeout)
	pushErr := crane.Push(image, destination, crane.Insecure, crane.WithContext(pushCtx))

	pushCancel()

	if pushErr != nil {
		return fmt.Errorf("push e2e client image to %s: %w", destination, pushErr)
	}

	s.images[clientRepository] = "docker.io/" + clientRepository + ":" + clientTag

	return nil
}

func writeClientLayer(path, binaryPath string, caPEM []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create e2e client image layer: %w", err)
	}

	writer := tar.NewWriter(file)

	writeErr := addFileToLayer(writer, "sbxr-e2e-client", binaryPath, 0o555)
	if writeErr == nil {
		writeErr = addBytesToLayer(writer, "test-ca.pem", caPEM, 0o444)
	}

	closeWriterErr := writer.Close()
	closeFileErr := file.Close()

	if err := errors.Join(writeErr, closeWriterErr, closeFileErr); err != nil {
		return fmt.Errorf("write e2e client image layer: %w", err)
	}

	return nil
}

func addFileToLayer(writer *tar.Writer, name, path string, mode int64) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open layer source %s: %w", path, err)
	}
	defer func() {
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat layer source %s: %w", path, err)
	}

	if err := writer.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     info.Size(),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("write layer header %s: %w", name, err)
	}

	if _, err := io.Copy(writer, file); err != nil {
		return fmt.Errorf("write layer content %s: %w", name, err)
	}

	return nil
}

func addBytesToLayer(writer *tar.Writer, name string, content []byte, mode int64) error {
	if err := writer.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("write layer header %s: %w", name, err)
	}

	if _, err := writer.Write(content); err != nil {
		return fmt.Errorf("write layer content %s: %w", name, err)
	}

	return nil
}

func (s *suite) writeGlobalConfig() error {
	configDirectory := filepath.Join(environmentValue(s.env, "XDG_CONFIG_HOME"), "sbxr")
	if err := os.MkdirAll(configDirectory, 0o700); err != nil {
		return fmt.Errorf("create global config directory: %w", err)
	}

	content := fmt.Sprintf(`# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/config.json
version: 1
dns:
  upstreams:
    - %q
`, s.testNetwork.Addresses.DNS)

	path := filepath.Join(configDirectory, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write global test config: %w", err)
	}

	return nil
}

func verifyArchiveChecksum(path string) error {
	expectedData, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return fmt.Errorf("read checksum: %w", err)
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("hash archive: %w", err)
	}

	expected := strings.TrimSpace(string(expectedData))
	actual := fmt.Sprintf("%x", hash.Sum(nil))

	if actual != expected {
		return fmt.Errorf("checksum is %s, want %s", actual, expected)
	}

	return nil
}

func readImageLocks(path string) ([]imageLock, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image lock: %w", err)
	}
	defer file.Close()

	var locks []imageLock

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.Fields(line)
		if len(fields) != 4 {
			return nil, fmt.Errorf("invalid image lock line %q", line)
		}

		digest := fields[2]
		if runtime.GOARCH == "arm64" {
			digest = fields[3]
		}

		if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
			return nil, fmt.Errorf("unsupported e2e architecture %s", runtime.GOARCH)
		}

		locks = append(locks, imageLock{
			repository: fields[0],
			tag:        fields[1],
			digest:     digest,
		})
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read image lock: %w", err)
	}

	return locks, nil
}

func (s *suite) run(t *testing.T, executable string, args ...string) commandResult {
	t.Helper()

	result, err := s.execute(t.Context(), s.commandTimeout, nil, executable, args...)
	if err != nil {
		t.Fatalf(
			"%s %s failed: %v\nstdout:\n%s\nstderr:\n%s",
			executable,
			strings.Join(args, " "),
			err,
			result.stdout,
			result.stderr,
		)
	}

	return result
}

func (s *suite) runFailure(t *testing.T, executable string, args ...string) commandResult {
	t.Helper()

	result, err := s.execute(t.Context(), s.commandTimeout, nil, executable, args...)
	if err == nil {
		t.Fatalf(
			"%s %s unexpectedly succeeded\nstdout:\n%s\nstderr:\n%s",
			executable,
			strings.Join(args, " "),
			result.stdout,
			result.stderr,
		)
	}

	return result
}

func (s *suite) execute(
	parent context.Context,
	timeout time.Duration,
	input io.Reader,
	executable string,
	args ...string,
) (commandResult, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = s.repoRoot
	cmd.Env = s.env
	cmd.Stdin = input

	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	record := fmt.Sprintf("$ %s %s\n%s%s", executable, strings.Join(args, " "), stdout.String(), stderr.String())
	s.recordCommand(record)

	result := commandResult{stdout: stdout.String(), stderr: stderr.String()}
	if ctx.Err() != nil {
		return result, fmt.Errorf("command timed out after %s: %w", timeout, ctx.Err())
	}

	if err != nil {
		return result, fmt.Errorf("run command: %w", err)
	}

	return result, nil
}

func (s *suite) cli(t *testing.T, args ...string) commandResult {
	t.Helper()
	return s.run(t, s.binary, args...)
}

func (s *suite) docker(t *testing.T, host string, args ...string) commandResult {
	t.Helper()

	contextArgs := make([]string, 0, 2+len(args))
	contextArgs = append(contextArgs, "--context", "sbxr-"+host)

	return s.run(t, "docker", append(contextArgs, args...)...)
}

func (s *suite) dockerFailure(t *testing.T, host string, args ...string) commandResult {
	t.Helper()

	contextArgs := make([]string, 0, 2+len(args))
	contextArgs = append(contextArgs, "--context", "sbxr-"+host)

	return s.runFailure(t, "docker", append(contextArgs, args...)...)
}

func (s *suite) dockerCleanup(t *testing.T, host string, args ...string) {
	t.Helper()

	contextArgs := make([]string, 0, 2+len(args))
	contextArgs = append(contextArgs, "--context", "sbxr-"+host)

	result, err := s.execute(context.Background(), cleanupTimeout, nil, "docker", append(contextArgs, args...)...)
	if err != nil {
		t.Errorf(
			"docker cleanup %s failed: %v\nstdout:\n%s\nstderr:\n%s",
			strings.Join(contextArgs, " "),
			err,
			result.stdout,
			result.stderr,
		)
	}
}

func (s *suite) writeHostConfig(t *testing.T, host string) {
	t.Helper()

	path := filepath.Join(environmentValue(s.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", host+".yaml")

	content := fmt.Sprintf(`# yaml-language-server: $schema=https://schemas.sbxr.dev/v1/host.json
version: 1
idle_timeout: 1h
registry_mirrors:
  - %s
egress:
  allow:
    - %s/32
ports:
  allow:
    - 20000-65535
`, s.registryURL, s.hostIP)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write host config %s: %v", path, err)
	}
}

func requireJSON(t *testing.T, value string) {
	t.Helper()

	var decoded any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, value)
	}
}

func requireJSONStream(t *testing.T, value string) {
	t.Helper()

	decoder := json.NewDecoder(strings.NewReader(value))
	values := 0

	for {
		var decoded any

		err := decoder.Decode(&decoded)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatalf("output is not a JSON stream: %v\n%s", err, value)
		}

		values++
	}

	if values == 0 {
		t.Fatal("JSON stream is empty")
	}
}

func environmentMap(environment []string) map[string]string {
	values := make(map[string]string, len(environment))
	for _, entry := range environment {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}

	return values
}

func sortedEnvironment(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	environment := make([]string, 0, len(keys))
	for _, key := range keys {
		environment = append(environment, key+"="+values[key])
	}

	return environment
}

func environmentValue(environment []string, key string) string {
	prefix := key + "="
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return value
		}
	}

	return ""
}

func (s *suite) recordCommand(record string) {
	s.commandRecordsMu.Lock()
	defer s.commandRecordsMu.Unlock()

	s.commandRecords.WriteString(record)
}

func (s *suite) commandLog() []byte {
	s.commandRecordsMu.Lock()
	defer s.commandRecordsMu.Unlock()

	return bytes.Clone(s.commandRecords.Bytes())
}

func (s *suite) collectArtifacts() error {
	if err := os.MkdirAll(s.artifactDir, 0o755); err != nil {
		return fmt.Errorf("create artifact directory: %w", err)
	}

	var collectionErr error
	if err := os.WriteFile(filepath.Join(s.artifactDir, "commands.log"), s.commandLog(), 0o600); err != nil {
		collectionErr = errors.Join(collectionErr, err)
	}

	if s.testNetwork != nil {
		data, err := json.MarshalIndent(s.testNetwork.Addresses, "", "  ")
		if err != nil {
			collectionErr = errors.Join(collectionErr, err)
		} else if err := os.WriteFile(
			filepath.Join(s.artifactDir, "test-network.json"),
			append(data, '\n'),
			0o600,
		); err != nil {
			collectionErr = errors.Join(collectionErr, err)
		}
	}

	for _, host := range s.hosts {
		if s.removedHosts[host] {
			continue
		}

		if err := s.collectHostArtifacts(host); err != nil {
			collectionErr = errors.Join(collectionErr, err)
		}
	}

	result, err := executePlain(context.Background(), s.env, s.repoRoot, "ps", "-axo", "pid=,command=")
	if writeErr := writeCommandArtifact(filepath.Join(s.artifactDir, "processes.log"), result, err); writeErr != nil {
		collectionErr = errors.Join(collectionErr, writeErr)
	}

	stateRoot := environmentValue(s.env, "XDG_STATE_HOME")
	if err := copyDiagnosticFiles(stateRoot, filepath.Join(s.artifactDir, "state")); err != nil {
		collectionErr = errors.Join(collectionErr, err)
	}

	return collectionErr
}

func (s *suite) collectHostArtifacts(host string) error {
	if err := os.MkdirAll(s.artifactDir, 0o755); err != nil {
		return fmt.Errorf("create artifact directory: %w", err)
	}

	var collectionErr error

	result, err := s.execute(context.Background(), cleanupTimeout, nil, s.binary, "host", "status", host, "--json")
	if writeErr := writeCommandArtifact(
		filepath.Join(s.artifactDir, host+"-status.log"),
		result,
		err,
	); writeErr != nil {
		collectionErr = errors.Join(collectionErr, writeErr)
	}

	result, err = s.execute(
		context.Background(),
		cleanupTimeout,
		strings.NewReader("journalctl --no-pager -o short-precise\nexit\n"),
		s.binary,
		"host",
		"shell",
		host,
	)
	if writeErr := writeCommandArtifact(
		filepath.Join(s.artifactDir, host+"-journal.log"),
		result,
		err,
	); writeErr != nil {
		collectionErr = errors.Join(collectionErr, writeErr)
	}

	destinationRoot := filepath.Join(s.artifactDir, "state", "hosts", host)
	if err := copyDiagnosticFiles(
		filepath.Join(environmentValue(s.env, "XDG_STATE_HOME"), "sbxr", "hosts", host),
		destinationRoot,
	); err != nil {
		collectionErr = errors.Join(collectionErr, err)
	}

	return collectionErr
}

func writeCommandArtifact(path string, result commandResult, commandErr error) error {
	var content strings.Builder
	if commandErr != nil {
		_, _ = fmt.Fprintf(&content, "error: %v\n", commandErr)
	}

	content.WriteString("stdout:\n")
	content.WriteString(result.stdout)
	content.WriteString("\nstderr:\n")
	content.WriteString(result.stderr)

	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		return fmt.Errorf("write artifact %s: %w", path, err)
	}

	return nil
}

func copyDiagnosticFiles(sourceRoot, destinationRoot string) error {
	err := filepath.WalkDir(sourceRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("walk diagnostic path %s: %w", path, walkErr)
		}

		if entry.IsDir() {
			return nil
		}

		name := strings.ToLower(entry.Name())
		if !strings.Contains(name, "log") && !strings.Contains(name, "console") && !strings.Contains(name, "journal") &&
			!strings.Contains(name, "audit") {
			return nil
		}

		relative, err := filepath.Rel(sourceRoot, path)
		if err != nil {
			return fmt.Errorf("resolve diagnostic path %s: %w", path, err)
		}

		destination := filepath.Join(destinationRoot, relative)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return fmt.Errorf("create diagnostic directory for %s: %w", destination, err)
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read diagnostic file %s: %w", path, err)
		}

		if err := os.WriteFile(destination, data, 0o600); err != nil {
			return fmt.Errorf("write diagnostic file %s: %w", destination, err)
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("copy diagnostic files: %w", err)
	}

	return nil
}

func (s *suite) cleanup() error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	var cleanupErr error

	for _, host := range slices.Backward(s.hosts) {
		if s.removedHosts[host] || !s.initialized {
			continue
		}

		result, err := s.execute(ctx, cleanupTimeout, nil, s.binary, "host", "remove", host, "--yes", "--json")
		if err != nil && !strings.Contains(result.stderr, `"code":"not_found"`) {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove host %s: %w", host, err))
		}
	}

	if s.initialized {
		if _, err := s.execute(ctx, cleanupTimeout, nil, s.binary, "daemon", "uninstall", "--yes"); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("uninstall daemon unit: %w", err))
		}
	}

	if err := s.removeSystemdUnitLink(ctx); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	processes, err := s.sbxrProcesses(ctx)
	if err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	for _, process := range processes {
		if strings.Contains(process.command, "__vm") || strings.Contains(process.command, "__netkeep") {
			cleanupErr = errors.Join(
				cleanupErr,
				fmt.Errorf("host process survived removal: %d %s", process.pid, process.command),
			)
		}

		if signalErr := syscall.Kill(
			process.pid,
			syscall.SIGTERM,
		); signalErr != nil &&
			!errors.Is(signalErr, syscall.ESRCH) {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("stop sbxr process %d: %w", process.pid, signalErr))
		}
	}

	if s.registry != nil {
		if err := s.registry.Close(ctx); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}

	if s.testNetwork != nil {
		if err := s.testNetwork.Close(ctx); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}

	if err := s.cleanupHostTrust(ctx); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	if err := s.waitForNoProcesses(ctx); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	if err := s.checkNoSockets(); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	if err := s.checkNoContexts(ctx); err != nil {
		cleanupErr = errors.Join(cleanupErr, err)
	}

	for _, host := range s.hosts {
		for _, path := range []string{
			filepath.Join(environmentValue(s.env, "XDG_CONFIG_HOME"), "sbxr", "hosts", host+".yaml"),
			filepath.Join(environmentValue(s.env, "XDG_STATE_HOME"), "sbxr", "hosts", host),
			filepath.Join(environmentValue(s.env, "XDG_RUNTIME_DIR"), "sbxr", "hosts", host),
		} {
			if _, err := os.Lstat(path); err == nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("host path remains: %s", path))
			} else if !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("inspect host path %s: %w", path, err))
			}
		}
	}

	if err := makeTreeRemovable(s.root); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("make e2e root removable: %w", err))
	} else if err := os.RemoveAll(s.root); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove e2e root: %w", err))
	}

	return cleanupErr
}

func makeTreeRemovable(root string) error {
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !entry.IsDir() {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect directory %s: %w", path, err)
		}

		if err := os.Chmod(path, info.Mode().Perm()|0o700); err != nil {
			return fmt.Errorf("make directory %s removable: %w", path, err)
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("walk e2e root %s: %w", root, err)
	}

	return nil
}

type processInfo struct {
	pid     int
	command string
}

func (s *suite) sbxrProcesses(ctx context.Context) ([]processInfo, error) {
	result, err := executePlain(ctx, s.env, s.repoRoot, "ps", "-axo", "pid=,command=")
	if err != nil {
		return nil, err
	}

	var processes []processInfo

	for line := range strings.Lines(result.stdout) {
		fields := strings.Fields(line)
		if len(fields) < 2 || (!strings.Contains(line, s.binary) && !strings.Contains(line, s.root)) {
			continue
		}

		pid, parseErr := strconv.Atoi(fields[0])
		if parseErr != nil {
			return nil, fmt.Errorf("parse process line %q: %w", line, parseErr)
		}

		command := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
		processes = append(processes, processInfo{pid: pid, command: command})
	}

	return processes, nil
}

func (s *suite) waitForNoProcesses(ctx context.Context) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		processes, err := s.sbxrProcesses(ctx)
		if err != nil {
			return err
		}

		if len(processes) == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("sbxr processes remain: %v: %w", processes, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (s *suite) checkNoSockets() error {
	var sockets []string

	roots := []string{s.root}

	runtimeRoot := filepath.Join(environmentValue(s.env, "XDG_RUNTIME_DIR"), "sbxr")
	if !strings.HasPrefix(runtimeRoot, s.root+string(filepath.Separator)) {
		roots = append(roots, runtimeRoot)
	}

	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}

			if walkErr != nil {
				return walkErr
			}

			info, err := entry.Info()
			if err != nil {
				return fmt.Errorf("inspect possible socket %s: %w", path, err)
			}

			if info.Mode()&os.ModeSocket != 0 {
				sockets = append(sockets, path)
			}

			return nil
		})
		if err != nil {
			return fmt.Errorf("scan e2e sockets under %s: %w", root, err)
		}
	}

	if len(sockets) != 0 {
		return fmt.Errorf("unix sockets remain: %s", strings.Join(sockets, ", "))
	}

	return nil
}

func (s *suite) checkNoContexts(ctx context.Context) error {
	result, err := executePlain(
		ctx,
		s.env,
		s.repoRoot,
		"docker",
		"context",
		"ls",
		"--format",
		"{{.Name}}",
	)
	if err != nil {
		return err
	}

	var contexts []string

	for line := range strings.Lines(result.stdout) {
		name := strings.TrimSpace(line)
		if strings.HasPrefix(name, "sbxr-") {
			contexts = append(contexts, name)
		}
	}

	if len(contexts) != 0 {
		return fmt.Errorf("Docker contexts remain: %s", strings.Join(contexts, ", "))
	}

	return nil
}

func executePlain(
	parent context.Context,
	environment []string,
	directory string,
	executable string,
	args ...string,
) (commandResult, error) {
	ctx, cancel := context.WithTimeout(parent, cleanupTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = directory
	cmd.Env = environment

	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	result := commandResult{stdout: stdout.String(), stderr: stderr.String()}
	if ctx.Err() != nil {
		return result, fmt.Errorf("execute %s: %w", executable, ctx.Err())
	}

	if err != nil {
		detail := strings.TrimSpace(result.stderr)
		if detail == "" {
			return result, fmt.Errorf("%s %s: %w", executable, strings.Join(args, " "), err)
		}

		return result, fmt.Errorf("%s %s: %w: %s", executable, strings.Join(args, " "), err, detail)
	}

	return result, nil
}
