// Command apt-mirror serves one Ubuntu snapshot to apt on loopback.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/logging"
)

const address = "127.0.0.1:18765"

var (
	repoPath   = regexp.MustCompile(`^(dists|pool)/([A-Za-z0-9][A-Za-z0-9._+~:-]*/)*[A-Za-z0-9][A-Za-z0-9._+~:-]*$`)
	errMissing = errors.New("not found upstream")
)

type mirror struct {
	logger    *slog.Logger
	snapshot  string
	arch      string
	cache     *os.Root
	blockPool bool
	client    *http.Client
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(context.Background(), logger); err != nil {
		logger.Error("apt mirror failed", logging.Err(err))
		os.Exit(1) //nolint:forbidigo // The command entry point owns the exit status.
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	var (
		m           mirror
		cache       string
		addressFile string
	)

	m.logger = logger
	flag.StringVar(&m.snapshot, "snapshot", "", "Ubuntu snapshot timestamp")
	flag.StringVar(&m.arch, "arch", "", "arm64 or amd64")
	flag.StringVar(&cache, "cache", "", "directory for this snapshot's dists tree")
	flag.StringVar(&addressFile, "address-file", "", "publish a dynamically allocated loopback address to this file")
	flag.BoolVar(&m.blockPool, "block-snapshot-pool", false, "skip the snapshot server for pool files")
	flag.Parse()

	_, err := time.Parse("20060102T150405Z", m.snapshot)
	if err != nil || (m.arch != "arm64" && m.arch != "amd64") || cache == "" || flag.NArg() != 0 {
		flag.Usage()
		return errors.New("invalid apt-mirror arguments")
	}

	if err := os.MkdirAll(cache, 0o700); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}

	m.cache, err = os.OpenRoot(cache)
	if err != nil {
		return fmt.Errorf("open cache directory: %w", err)
	}

	defer func() { _ = m.cache.Close() }()

	m.client = newClient()

	listener, err := listen(ctx, addressFile)
	if err != nil {
		return fmt.Errorf("listen for apt requests: %w", err)
	}

	srv := &http.Server{ //nolint:exhaustruct_v5 // Use defaults for optional server hooks.
		Handler: &m, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: time.Minute, WriteTimeout: 10 * time.Minute,
	}

	return fmt.Errorf("serve apt requests: %w", srv.Serve(listener))
}

func listen(ctx context.Context, addressFile string) (net.Listener, error) {
	bind := address
	if addressFile != "" {
		bind = "127.0.0.1:0"
	}

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp4", bind)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", bind, err)
	}

	if addressFile != "" {
		if err := publishAddress(addressFile, listener.Addr().String()); err != nil {
			_ = listener.Close()
			return nil, err
		}
	}

	return listener, nil
}

func publishAddress(filename, selected string) error {
	f, err := os.CreateTemp(filepath.Dir(filename), ".apt-mirror-address-*")
	if err != nil {
		return fmt.Errorf("create address file: %w", err)
	}
	defer func() { _ = os.Remove(f.Name()) }()

	if _, err := fmt.Fprintln(f, selected); err != nil {
		_ = f.Close()
		return fmt.Errorf("write address file: %w", err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close address file: %w", err)
	}

	if err := os.Rename(f.Name(), filename); err != nil {
		return fmt.Errorf("publish address file: %w", err)
	}

	return nil
}

func newClient() *http.Client {
	return &http.Client{ //nolint:exhaustruct_v5 // Default transport, no cookies.
		Timeout: 90 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) < 4 && r.URL.Scheme == "https" && r.URL.User == nil &&
				(r.URL.Host == via[0].URL.Host || (via[0].URL.Host == "launchpad.net" && r.URL.Host == "launchpadlibrarian.net")) {
				return nil
			}

			return errors.New("unexpected upstream redirect")
		},
	}
}

func (m *mirror) sources(rel string) []string {
	snapshot := "https://snapshot.ubuntu.com/ubuntu/" + m.snapshot + "/" + rel
	if strings.HasPrefix(rel, "dists/") {
		return []string{snapshot}
	}

	archive := "https://archive.ubuntu.com/ubuntu/"
	if m.arch == "arm64" {
		archive = "https://ports.ubuntu.com/ubuntu-ports/"
	}

	sources := []string{snapshot, archive + rel, "https://launchpad.net/ubuntu/+archive/primary/+files/" + path.Base(rel)}
	if m.blockPool {
		return sources[1:]
	}

	return sources
}

func (m *mirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		return
	}

	rel, ok := strings.CutPrefix(r.URL.Path, "/ubuntu/"+m.snapshot+"/")

	allowedAuthority := !r.URL.IsAbs() || (r.URL.Scheme == "http" && r.URL.User == nil &&
		(r.URL.Host == address || r.URL.Host == "localhost:18765"))
	if !ok || !repoPath.MatchString(rel) || !allowedAuthority || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}

	f, err := m.file(r.Context(), rel)
	if err != nil {
		if errors.Is(err, errMissing) {
			http.NotFound(w, r)
			return
		}

		m.logger.ErrorContext(r.Context(), "mirror fetch failed", slog.String(logging.KeyPath, rel), logging.Err(err))
		http.Error(w, "mirror fetch failed", http.StatusBadGateway)

		return
	}

	defer func() { _ = f.Close() }()

	http.ServeContent(w, r, path.Base(rel), time.Time{}, f)
}

func (m *mirror) file(ctx context.Context, rel string) (*os.File, error) {
	index := strings.HasPrefix(rel, "dists/")

	if index {
		f, err := m.cache.Open(rel)
		if err == nil {
			return f, nil
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("open cached index: %w", err)
		}

		if err := m.cache.MkdirAll(path.Dir(rel), 0o700); err != nil {
			return nil, fmt.Errorf("create index directory: %w", err)
		}
	}

	tmp, err := os.CreateTemp(m.cache.Name(), ".fetch-*")
	if err != nil {
		return nil, fmt.Errorf("create download file: %w", err)
	}

	defer func() { _ = m.cache.Remove(path.Base(tmp.Name())) }()

	if err := m.fetch(ctx, rel, tmp); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	// Link publishes complete bytes without replacing another worker's index.
	if index {
		if err := tmp.Close(); err != nil {
			return nil, fmt.Errorf("close new index: %w", err)
		}

		if err := m.cache.Link(path.Base(tmp.Name()), rel); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("publish new index: %w", err)
		}

		f, err := m.cache.Open(rel)
		if err != nil {
			return nil, fmt.Errorf("open published index: %w", err)
		}

		return f, nil
	}

	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("rewind downloaded package: %w", err)
	}

	return tmp, nil
}

func (m *mirror) fetch(ctx context.Context, rel string, dst *os.File) error {
	var failures []error

	for _, source := range m.sources(rel) {
		for attempt := range 2 {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("fetch canceled: %w", err)
			}

			if err := dst.Truncate(0); err != nil {
				return fmt.Errorf("truncate download: %w", err)
			}

			if _, err := dst.Seek(0, io.SeekStart); err != nil {
				return fmt.Errorf("rewind download: %w", err)
			}

			err := m.download(ctx, source, dst)
			if err == nil {
				return nil
			}

			if errors.Is(err, errMissing) {
				break
			}

			if attempt == 1 {
				failures = append(failures, fmt.Errorf("%s: %w", source, err))
			}
		}
	}

	if len(failures) == 0 {
		return errMissing
	}

	return errors.Join(failures...)
}

func (m *mirror) download(ctx context.Context, source string, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return fmt.Errorf("construct upstream request: %w", err)
	}

	req.Header.Set("Accept-Encoding", "identity")

	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("contact upstream: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		if _, err := io.Copy(dst, resp.Body); err != nil {
			return fmt.Errorf("copy upstream response: %w", err)
		}

		return nil
	case http.StatusNotFound, http.StatusGone:
		return errMissing
	default:
		return errors.New(resp.Status)
	}
}
