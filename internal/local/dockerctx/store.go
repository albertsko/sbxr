package dockerctx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
)

const (
	defaultContextName = "default"
	dockerEndpointName = "docker"
	managedMetadataKey = "dev.sbxr.owner"
	managedMetadata    = "sbxr/v1"
	contextDescription = "Managed by sbxr"
)

var (
	contextNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]+$`)

	// ErrConflict means the requested name belongs to a Docker context not managed by sbxr.
	ErrConflict = errors.New("docker context conflicts with a context not managed by sbxr")
)

// Options identifies a Docker CLI context and its context-store directory.
type Options struct {
	DockerConfigDir string
	Name            string
	Host            string
}

type metadataFile struct {
	Name      string                      `json:"Name"`
	Metadata  map[string]any              `json:"Metadata"`
	Endpoints map[string]endpointMetadata `json:"Endpoints"`
}

type endpointMetadata struct {
	Host          string `json:"Host"`
	SkipTLSVerify bool   `json:"SkipTLSVerify"`
}

type dockerConfig struct {
	CurrentContext string `json:"currentContext"`
}

// Create adds or updates an sbxr-owned Docker context without selecting it.
func Create(ctx context.Context, options Options) error {
	configDir, err := resolveConfigDir(options.DockerConfigDir)
	if err != nil {
		return err
	}

	if err := validateContextName(options.Name); err != nil {
		return err
	}

	if err := validateHost(options.Host); err != nil {
		return err
	}

	path := metadataPath(configDir, options.Name)

	current, exists, err := readMetadata(path)
	if err != nil {
		return err
	}

	if exists {
		if current.Name != options.Name || !ownedBySBXR(current) {
			return fmt.Errorf("%w: %q already exists at %s", ErrConflict, options.Name, path)
		}

		endpoint, ok := current.Endpoints[dockerEndpointName]
		if ok && endpoint.Host == options.Host && !endpoint.SkipTLSVerify {
			return nil
		}
	}

	metadata := metadataFile{
		Name: options.Name,
		Metadata: map[string]any{
			"Description":      contextDescription,
			managedMetadataKey: managedMetadata,
		},
		Endpoints: map[string]endpointMetadata{
			dockerEndpointName: {
				Host:          options.Host,
				SkipTLSVerify: false,
			},
		},
	}

	data, err := json.Marshal(metadata, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode Docker context %q metadata: %w", options.Name, err)
	}

	if err := atomicWrite(ctx, path, data); err != nil {
		return fmt.Errorf("write Docker context %q: %w", options.Name, err)
	}

	return nil
}

// Remove deletes an sbxr-owned Docker context without changing the selected context.
func Remove(ctx context.Context, options Options) error {
	configDir, err := resolveConfigDir(options.DockerConfigDir)
	if err != nil {
		return err
	}

	if err := validateContextName(options.Name); err != nil {
		return err
	}

	path := metadataPath(configDir, options.Name)

	current, exists, err := readMetadata(path)
	if err != nil {
		return err
	}

	if !exists {
		return nil
	}

	if current.Name != options.Name || !ownedBySBXR(current) {
		return fmt.Errorf("%w: refuse to remove %q at %s", ErrConflict, options.Name, path)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("remove Docker context %q: %w", options.Name, err)
	}

	contextID := contextID(options.Name)
	metaDir := filepath.Dir(path)
	tlsDir := filepath.Join(configDir, "contexts", "tls", contextID)

	if err := removeContextDir(metaDir); err != nil {
		return fmt.Errorf("remove Docker context %q metadata: %w", options.Name, err)
	}

	if err := removeContextDir(tlsDir); err != nil {
		return fmt.Errorf("remove Docker context %q TLS data: %w", options.Name, err)
	}

	removeEmptyParents(configDir, filepath.Dir(metaDir))
	removeEmptyParents(configDir, filepath.Dir(tlsDir))

	return nil
}

// Exists reports whether a Docker context with the requested name exists.
func Exists(ctx context.Context, options Options) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("inspect Docker context %q: %w", options.Name, err)
	}

	configDir, err := resolveConfigDir(options.DockerConfigDir)
	if err != nil {
		return false, err
	}

	if err := validateContextName(options.Name); err != nil {
		return false, err
	}

	metadata, exists, err := readMetadata(metadataPath(configDir, options.Name))
	if err != nil {
		return false, err
	}

	if exists && metadata.Name != options.Name {
		return false, fmt.Errorf(
			"docker context metadata at %s names %q, want %q",
			metadataPath(configDir, options.Name),
			metadata.Name,
			options.Name,
		)
	}

	return exists, nil
}

// CurrentContext returns the Docker CLI's selected context without changing it.
func CurrentContext(ctx context.Context, options Options) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("read current Docker context: %w", err)
	}

	if current := os.Getenv("DOCKER_CONTEXT"); current != "" {
		return current, nil
	}

	configDir, err := resolveConfigDir(options.DockerConfigDir)
	if err != nil {
		return "", err
	}

	path := filepath.Join(configDir, "config.json")

	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultContextName, nil
	}

	if err != nil {
		return "", fmt.Errorf("inspect Docker config %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("docker config %s must be a regular file, not a symlink", path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read Docker config %s: %w", path, err)
	}

	var config dockerConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return "", fmt.Errorf("decode Docker config %s: %w", path, err)
	}

	if config.CurrentContext == "" {
		return defaultContextName, nil
	}

	return config.CurrentContext, nil
}

func resolveConfigDir(explicit string) (string, error) {
	dir := explicit
	if dir == "" {
		dir = os.Getenv("DOCKER_CONFIG")
	}

	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory for Docker config: %w", err)
		}

		dir = filepath.Join(home, ".docker")
	}

	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve Docker config directory %q: %w", dir, err)
	}

	return filepath.Clean(absolute), nil
}

func validateContextName(name string) error {
	if !contextNamePattern.MatchString(name) {
		return fmt.Errorf(
			"docker context name %q is invalid; names must match %s",
			name,
			contextNamePattern,
		)
	}

	return nil
}

func validateHost(host string) error {
	parsed, err := url.Parse(host)
	if err != nil {
		return fmt.Errorf("parse Docker context host %q: %w", host, err)
	}

	if parsed.Scheme != "unix" ||
		parsed.Host != "" ||
		!filepath.IsAbs(parsed.Path) ||
		parsed.RawQuery != "" ||
		parsed.Fragment != "" ||
		parsed.User != nil {
		return fmt.Errorf("docker context host must be an absolute unix socket URL, got %q", host)
	}

	return nil
}

func contextID(name string) string {
	digest := sha256.Sum256([]byte(name))

	return hex.EncodeToString(digest[:])
}

func metadataPath(configDir, name string) string {
	return filepath.Join(configDir, "contexts", "meta", contextID(name), "meta.json")
}

func readMetadata(path string) (metadataFile, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return metadataFile{}, false, nil
	}

	if err != nil {
		return metadataFile{}, false, fmt.Errorf("inspect Docker context metadata %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return metadataFile{}, false, fmt.Errorf(
			"docker context metadata %s must be a regular file, not a symlink",
			path,
		)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return metadataFile{}, false, fmt.Errorf("read Docker context metadata %s: %w", path, err)
	}

	var metadata metadataFile
	if err := json.Unmarshal(data, &metadata); err != nil {
		return metadataFile{}, false, fmt.Errorf("decode Docker context metadata %s: %w", path, err)
	}

	return metadata, true, nil
}

func ownedBySBXR(metadata metadataFile) bool {
	owner, ok := metadata.Metadata[managedMetadataKey].(string)

	return ok && owner == managedMetadata
}

func atomicWrite(ctx context.Context, path string, data []byte) (returnErr error) {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("stage %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := ensureDirectory(dir); err != nil {
		return err
	}

	file, err := os.CreateTemp(dir, ".meta.json.tmp-")
	if err != nil {
		return fmt.Errorf("create staged Docker context metadata in %s: %w", dir, err)
	}

	tempPath := file.Name()
	defer func() {
		returnErr = errors.Join(returnErr, closeStagedFile(file), removeStagedFile(tempPath))
	}()

	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("write staged Docker context metadata %s: %w", tempPath, err)
	}

	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync staged Docker context metadata %s: %w", tempPath, err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close staged Docker context metadata %s: %w", tempPath, err)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("commit %s: %w", path, err)
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace Docker context metadata %s: %w", path, err)
	}

	if err := syncDirectory(dir); err != nil {
		return err
	}

	return nil
}

func ensureDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create Docker context directory %s: %w", path, err)
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect Docker context directory %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("docker context path %s must be a directory, not a symlink", path)
	}

	return nil
}

func removeContextDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect context directory %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("context path %s must be a directory, not a symlink", path)
	}

	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove context directory %s: %w", path, err)
	}

	return nil
}

func removeEmptyParents(configDir, start string) {
	contextsDir := filepath.Join(configDir, "contexts")
	for path := start; path != configDir && path != filepath.Dir(path); path = filepath.Dir(path) {
		if err := os.Remove(path); err != nil {
			return
		}

		if path == contextsDir {
			return
		}
	}
}

func closeStagedFile(file *os.File) error {
	if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("close staged Docker context metadata: %w", err)
	}

	return nil
}

func removeStagedFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove staged Docker context metadata %s: %w", path, err)
	}

	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open Docker context directory %s for sync: %w", path, err)
	}

	syncErr := directory.Sync()
	closeErr := directory.Close()

	if syncErr != nil {
		syncErr = fmt.Errorf("sync Docker context directory %s: %w", path, syncErr)
	}

	if closeErr != nil {
		closeErr = fmt.Errorf("close Docker context directory %s: %w", path, closeErr)
	}

	return errors.Join(syncErr, closeErr)
}
