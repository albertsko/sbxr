package host

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"

	"github.com/albertsko/sbxr/internal/host/vm"
	"github.com/albertsko/sbxr/internal/protocol"
	"github.com/albertsko/sbxr/internal/protocol/workload"
)

type projectRoot struct {
	root     *os.Root
	readOnly bool
}

func openProjects(shares []protocol.Share) ([]projectRoot, error) {
	var roots []projectRoot

	for _, s := range shares {
		root, err := os.OpenRoot(s.Path)
		if err != nil {
			closeProjects(roots)
			return nil, fmt.Errorf("open approved share: %w", err)
		}

		roots = append(roots, projectRoot{root: root, readOnly: s.ReadOnly})
	}

	return roots, nil
}

func closeProjects(roots []projectRoot) {
	for _, r := range roots {
		_ = r.root.Close()
	}
}

var workloadTag = regexp.MustCompile(`^bind-[0-9a-f]{16}$`)

func projectDevices(r io.Reader, roots []projectRoot) ([]vm.Share, []*os.File, error) {
	raw, err := workload.ReadString(r)
	if err != nil {
		return nil, nil, fmt.Errorf("read requested project devices: %w", err)
	}

	var requested []workload.ProjectMount
	if err := json.Unmarshal([]byte(raw), &requested); err != nil {
		return nil, nil, fmt.Errorf("decode requested project devices: %w", err)
	}

	devices := make([]vm.Share, 0, len(requested))
	files := make([]*os.File, 0, len(requested))

	seen := map[string]bool{}
	for _, s := range requested {
		if s.Index < 0 || s.Index >= len(roots) || !filepath.IsLocal(s.Relative) || !workloadTag.MatchString(s.Tag) || seen[s.Tag] {
			closeFiles(files)
			return nil, nil, fmt.Errorf("invalid workload project device")
		}

		seen[s.Tag] = true

		f, err := roots[s.Index].root.Open(s.Relative)
		if err != nil {
			closeFiles(files)
			return nil, nil, fmt.Errorf("open selected project directory: %w", err)
		}

		files = append(files, f)

		info, err := f.Stat()
		if err != nil || !info.IsDir() {
			closeFiles(files)
			return nil, nil, fmt.Errorf("project device requires a directory")
		}

		fd := strconv.Itoa(2 + len(files))

		path := "/proc/self/fd/" + fd + "/."
		if runtime.GOOS == darwin {
			path = "/dev/fd/" + fd
		}

		devices = append(devices, vm.Share{Tag: s.Tag, Path: path, ReadOnly: s.ReadOnly || roots[s.Index].readOnly})
	}

	return devices, files, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
