package dockerproxy

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy/trust"
)

const (
	maxImageRootBytes   = 4 << 20
	maxImageRootArchive = maxImageRootBytes + (1 << 20)
	maxImageRootLinks   = 32
	probeCleanupTimeout = 10 * time.Second
	probeLabel          = "dev.sbxr.image-root-probe"
)

// ImageSource inspects immutable Docker images and extracts their public trust roots.
type ImageSource struct {
	dockerSocket string
	transport    *http.Transport
}

type archiveEntry struct {
	data       []byte
	linkTarget string
	symlink    bool
}

// NewImageSource returns an image source backed by the private Docker Engine socket.
func NewImageSource(dockerSocket string) *ImageSource {
	if dockerSocket == "" {
		dockerSocket = defaultDockerSocket
	}

	source := &ImageSource{
		dockerSocket: dockerSocket,
		transport:    nil,
	}
	source.transport = source.newTransport()

	return source
}

// Inspect resolves an image reference to immutable metadata.
func (source *ImageSource) Inspect(ctx context.Context, image string) (trust.Image, error) {
	if image == "" {
		return trust.Image{}, errors.New("image reference is empty")
	}

	response, err := source.request(ctx, http.MethodGet, "/images/"+image+"/json", nil, nil)
	if err != nil {
		return trust.Image{}, err
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return trust.Image{}, fmt.Errorf("read Docker image metadata: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return trust.Image{}, dockerResponseError(response.StatusCode, body)
	}

	var metadata struct {
		ID     string `json:"Id"`
		Config *struct {
			Env []string `json:"Env"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(body, &metadata); err != nil {
		return trust.Image{}, fmt.Errorf("decode Docker image metadata: %w", err)
	}

	if metadata.ID == "" {
		return trust.Image{}, errors.New("docker image metadata has no immutable ID")
	}

	var environment []string
	if metadata.Config != nil {
		environment = slices.Clone(metadata.Config.Env)
	}

	return trust.Image{ID: metadata.ID, Env: environment}, nil
}

// Roots reads the first existing candidate from a never-started immutable-image probe.
func (source *ImageSource) Roots(
	ctx context.Context,
	imageID string,
	candidates []string,
) (roots []byte, found bool, retErr error) {
	if !strings.HasPrefix(imageID, "sha256:") {
		return nil, false, errors.New("image root extraction needs an immutable image ID")
	}

	if len(candidates) == 0 {
		return nil, false, errors.New("image root extraction needs candidate paths")
	}

	probeName, err := newProbeName()
	if err != nil {
		return nil, false, err
	}

	containerID, err := source.createProbe(ctx, probeName, imageID)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeCleanupTimeout)
		defer cancel()

		cleanupErr := source.removeProbe(cleanupCtx, probeName)

		return nil, false, errors.Join(err, cleanupErr)
	}

	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeCleanupTimeout)
		defer cancel()

		retErr = errors.Join(retErr, source.removeProbe(cleanupCtx, containerID))
	}()

	for _, candidate := range candidates {
		roots, found, err = source.readProbePath(ctx, containerID, candidate)
		if err != nil {
			return nil, false, err
		}

		if found {
			return roots, true, nil
		}
	}

	return nil, false, nil
}

// Close closes idle private-Docker connections.
func (source *ImageSource) Close() {
	source.transport.CloseIdleConnections()
}

func (source *ImageSource) createProbe(ctx context.Context, name, imageID string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"Image": imageID,
		"Cmd":   []string{"/never-started"},
		"Labels": map[string]string{
			probeLabel: "true",
		},
		"HostConfig": map[string]any{
			"NetworkMode": "none",
		},
	})
	if err != nil {
		return "", fmt.Errorf("encode image-root probe: %w", err)
	}

	response, err := source.request(
		ctx,
		http.MethodPost,
		"/containers/create",
		url.Values{"name": {name}},
		bytes.NewReader(body),
	)
	if err != nil {
		return "", fmt.Errorf("create image-root probe: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	responseBody, err := readBoundedResponse(response, maxCreateResponse)
	if err != nil {
		return "", fmt.Errorf("read image-root probe response: %w", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", dockerResponseError(response.StatusCode, responseBody)
	}

	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(responseBody, &created); err != nil {
		return "", fmt.Errorf("decode image-root probe response: %w", err)
	}

	if created.ID == "" {
		return "", errors.New("docker returned no image-root probe ID")
	}

	return created.ID, nil
}

func (source *ImageSource) readProbePath(
	ctx context.Context,
	containerID, candidate string,
) ([]byte, bool, error) {
	current, err := cleanImagePath(candidate)
	if err != nil {
		return nil, false, err
	}

	visited := make(map[string]struct{}, maxImageRootLinks)
	for range maxImageRootLinks {
		if _, ok := visited[current]; ok {
			return nil, false, errors.New("image trust root contains a symlink loop")
		}

		visited[current] = struct{}{}

		entry, found, err := source.readArchiveEntry(ctx, containerID, current)
		if err != nil {
			return nil, false, err
		}

		if !found {
			if current == candidate {
				return nil, false, nil
			}

			return nil, false, errors.New("image trust root symlink target is absent")
		}

		if !entry.symlink {
			return entry.data, true, nil
		}

		current, err = resolveImageLink(current, entry.linkTarget)
		if err != nil {
			return nil, false, err
		}
	}

	return nil, false, fmt.Errorf("image trust root exceeds %d symlinks", maxImageRootLinks)
}

func (source *ImageSource) readArchiveEntry(
	ctx context.Context,
	containerID, containerPath string,
) (archiveEntry, bool, error) {
	response, err := source.request(
		ctx,
		http.MethodGet,
		"/containers/"+containerID+"/archive",
		url.Values{"path": {containerPath}},
		nil,
	)
	if err != nil {
		return archiveEntry{}, false, fmt.Errorf("read image-root archive: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode == http.StatusNotFound {
		if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, maxMetadataBody)); err != nil {
			return archiveEntry{}, false, fmt.Errorf("discard missing image-root response: %w", err)
		}

		return archiveEntry{}, false, nil
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataBody+1))
		if err != nil {
			return archiveEntry{}, false, fmt.Errorf("read image-root archive error: %w", err)
		}

		if len(body) > maxMetadataBody {
			return archiveEntry{}, false, errors.New("image-root archive error is too large")
		}

		return archiveEntry{}, false, dockerResponseError(response.StatusCode, body)
	}

	entry, err := decodeImageRootArchive(response.Body)
	if err != nil {
		return archiveEntry{}, false, err
	}

	return entry, true, nil
}

func (source *ImageSource) removeProbe(ctx context.Context, container string) error {
	response, err := source.request(
		ctx,
		http.MethodDelete,
		"/containers/"+container,
		url.Values{"force": {"1"}, "v": {"1"}},
		nil,
	)
	if err != nil {
		return fmt.Errorf("remove image-root probe: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	body, err := readBoundedResponse(response, maxMetadataBody)
	if err != nil {
		return fmt.Errorf("read image-root probe removal: %w", err)
	}

	if response.StatusCode == http.StatusNotFound {
		return nil
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return dockerResponseError(response.StatusCode, body)
	}

	return nil
}

func (source *ImageSource) request(
	ctx context.Context,
	method, requestPath string,
	query url.Values,
	body io.Reader,
) (*http.Response, error) {
	requestURL := new(url.URL)
	requestURL.Scheme = dockerURLScheme
	requestURL.Host = dockerURLHost
	requestURL.Path = requestPath
	requestURL.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, method, requestURL.String(), body)
	if err != nil {
		return nil, fmt.Errorf("create private Docker request: %w", err)
	}

	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := source.transport.RoundTrip(request)
	if err != nil {
		return nil, fmt.Errorf("call private Docker Engine: %w", err)
	}

	return response, nil
}

func (source *ImageSource) newTransport() *http.Transport {
	transport := new(http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialer := new(net.Dialer)
		dialer.Timeout = dockerDialTimeout

		connection, err := dialer.DialContext(ctx, "unix", source.dockerSocket)
		if err != nil {
			return nil, fmt.Errorf("dial private Docker socket: %w", err)
		}

		return connection, nil
	}
	transport.ForceAttemptHTTP2 = false
	transport.DisableCompression = true
	transport.MaxIdleConns = 4
	transport.MaxIdleConnsPerHost = 4
	transport.IdleConnTimeout = 30 * time.Second
	transport.TLSHandshakeTimeout = 0
	transport.ResponseHeaderTimeout = 0
	transport.ExpectContinueTimeout = time.Second

	return transport
}

func newProbeName() (string, error) {
	token, err := newRequestID()
	if err != nil {
		return "", fmt.Errorf("create image-root probe name: %w", err)
	}

	return "sbxr-image-root-" + token, nil
}

func cleanImagePath(value string) (string, error) {
	if !path.IsAbs(value) || path.Clean(value) != value {
		return "", errors.New("image trust root candidate must be a clean absolute path")
	}

	return value, nil
}

func resolveImageLink(source, target string) (string, error) {
	var components []string
	if !path.IsAbs(target) {
		components = splitImagePath(path.Dir(source))
	}

	for component := range strings.SplitSeq(target, "/") {
		switch component {
		case "", ".":
			continue
		case "..":
			if len(components) == 0 {
				return "", errors.New("image trust root symlink escapes the image root")
			}

			components = components[:len(components)-1]
		default:
			components = append(components, component)
		}
	}

	return "/" + strings.Join(components, "/"), nil
}

func splitImagePath(value string) []string {
	var components []string

	for component := range strings.SplitSeq(value, "/") {
		if component != "" {
			components = append(components, component)
		}
	}

	return components
}

func decodeImageRootArchive(reader io.Reader) (archiveEntry, error) {
	limited := &io.LimitedReader{R: reader, N: maxImageRootArchive + 1}
	archive := tar.NewReader(limited)

	header, err := archive.Next()
	if err != nil {
		return archiveEntry{}, fmt.Errorf("read image-root archive header: %w", err)
	}

	switch header.Typeflag {
	case tar.TypeReg:
		if header.Size > maxImageRootBytes {
			return archiveEntry{}, fmt.Errorf("image trust root exceeds %d bytes", maxImageRootBytes)
		}

		data, err := io.ReadAll(archive)
		if err != nil {
			return archiveEntry{}, fmt.Errorf("read image trust root: %w", err)
		}

		if limited.N <= 0 {
			return archiveEntry{}, errors.New("image-root archive is too large")
		}

		return archiveEntry{data: data, linkTarget: "", symlink: false}, nil
	case tar.TypeSymlink:
		if header.Linkname == "" {
			return archiveEntry{}, errors.New("image trust root has an empty symlink target")
		}

		return archiveEntry{data: nil, linkTarget: header.Linkname, symlink: true}, nil
	default:
		return archiveEntry{}, errors.New("image trust root is not a regular file or symlink")
	}
}
