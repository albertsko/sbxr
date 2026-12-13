package build

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
)

// Inspect source, not just packages selected by the host's build tags.
func TestImportBoundaries(t *testing.T) {
	t.Parallel()

	root := os.DirFS("../..")
	for _, dir := range []string{"cmd", "internal", "pkg"} {
		if _, err := fs.Stat(root, dir); os.IsNotExist(err) {
			continue
		}

		err := fs.WalkDir(root, dir, func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".go") {
				return err
			}

			data, err := fs.ReadFile(root, file)
			if err != nil {
				return fmt.Errorf("read source: %w", err)
			}

			src, err := parser.ParseFile(token.NewFileSet(), file, data, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse imports: %w", err)
			}

			for _, spec := range src.Imports {
				name, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return fmt.Errorf("read import path in %s: %w", file, err)
				}

				if !allowed(path.Dir(file), name) {
					t.Errorf("%s must not import %s (SBXRv2.md, Repository Layout)", file, name)
				}
			}

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func allowed(from, name string) bool {
	const (
		module = "github.com/albertsko/sbxr/"
		build  = "internal/build"
		host   = "internal/host"
		guest  = "internal/guest"
	)

	within := func(dir, tree string) bool {
		return dir == tree || strings.HasPrefix(dir, tree+"/")
	}
	to := strings.TrimPrefix(name, module)

	switch {
	case within(from, build):
		first, _, _ := strings.Cut(name, "/")

		return within(to, build) || !strings.Contains(first, ".") && name != "C"
	case within(to, build):
		return from == "cmd/sbxr-build"
	case within(from, host):
		return !within(to, guest)
	case within(from, guest):
		return !within(to, host)
	case within(from, "internal/proto"), within(from, "pkg/debug"):
		return !within(to, host) && !within(to, guest)
	default:
		return true
	}
}
