package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/albertsko/sbxr/internal/protocol"
)

func checkShares(shares []protocol.Share, state string) error {
	seen := make(map[string]bool)
	for _, s := range shares {
		if !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path || seen[s.Path] {
			return fmt.Errorf("expected a unique absolute share path: %q", s.Path)
		}

		path, err := filepath.EvalSymlinks(s.Path)
		if err != nil {
			return fmt.Errorf("resolve share: %w", err)
		}

		if path != s.Path {
			return fmt.Errorf("use the resolved share path %s", path)
		}

		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("inspect share: %w", err)
		}

		if !info.IsDir() {
			return fmt.Errorf("share %s must be a directory", path)
		}

		if path == "/" || path == state || strings.HasPrefix(state, path+"/") || strings.HasPrefix(path, state+"/") {
			return fmt.Errorf("share %s overlaps private sbxr state", path)
		}

		seen[path] = true
	}

	return nil
}
