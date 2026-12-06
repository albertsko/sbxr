package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/albertsko/sbxr/internal/guest/bootfiles"
)

type pristineUnits struct {
	image fs.FS
}

var _ fs.ReadLinkFS = pristineUnits{}

func pristineUnitFS(image fs.FS) fs.FS {
	return pristineUnits{image: image}
}

func (p pristineUnits) source(name string) fs.FS {
	if name == "run" || strings.HasPrefix(name, "run/") {
		return bootfiles.Files
	}

	return p.image
}

func (p pristineUnits) Open(name string) (fs.File, error) {
	file, err := p.source(name).Open(name)
	if err != nil {
		return nil, fmt.Errorf("open pristine unit %s: %w", name, err)
	}

	return file, nil
}

func (p pristineUnits) ReadLink(name string) (string, error) {
	if _, err := fs.Lstat(p.source(name), name); err != nil {
		return "", fmt.Errorf("stat pristine unit link %s: %w", name, err)
	}

	target, err := fs.ReadLink(p.source(name), name)
	if err != nil {
		return "", fmt.Errorf("read pristine unit link %s: %w", name, err)
	}

	return target, nil
}

func (p pristineUnits) Lstat(name string) (fs.FileInfo, error) {
	info, err := fs.Lstat(p.source(name), name)
	if err != nil {
		return nil, fmt.Errorf("lstat pristine unit %s: %w", name, err)
	}

	return info, nil
}

type imageUnits struct {
	fragments map[string]string
	aliases   map[string]string
	dropIns   map[string][]string
}

// systemd.unit(5): fragment lookup stops at the first name; drop-ins from several directories merge.
// Ambiguous alias, mask, template, or same-named drop-in cases never establish a trusted digest.
func imageBaseline(ctx context.Context, image fs.FS, dirs []string) (map[string][sha256.Size]byte, error) {
	index := imageUnits{make(map[string]string), make(map[string]string), make(map[string][]string)}

	for _, dir := range dirs {
		if !strings.HasPrefix(dir, "/") || !fs.ValidPath(dir[1:]) {
			return nil, fmt.Errorf("invalid image unit directory %q", dir)
		}

		if err := index.scan(image, dir[1:]); err != nil {
			return nil, err
		}
	}

	baseline := make(map[string][sha256.Size]byte)

	for name, file := range index.fragments {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("index image units: %w", err)
		}

		if file == "" || strings.Contains(name, "@") {
			continue
		}

		if digest, ok := index.digest(image, name, file); ok {
			baseline[name] = digest
		}
	}

	return baseline, nil
}

func (index imageUnits) scan(image fs.FS, dir string) error {
	entries, err := imageUnitEntries(image, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("list image unit directory %s: %w", dir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		file := path.Join(dir, name)

		if scope, ok := strings.CutSuffix(name, ".d"); ok {
			if err := index.scanDropIns(image, scope, file, entry); err != nil {
				return err
			}

			continue
		}

		if _, seen := index.fragments[name]; seen || !isWorkUnit(name) {
			continue
		}

		index.fragments[name] = ""

		switch {
		case entry.Type().IsRegular():
			index.fragments[name] = "/" + file
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := fs.ReadLink(image, file)
			if err != nil {
				return fmt.Errorf("read image unit link %s: %w", file, err)
			}

			index.aliases[name] = path.Base(target)
		}
	}

	return nil
}

func (index imageUnits) scanDropIns(image fs.FS, scope, dir string, entry fs.DirEntry) error {
	if !entry.IsDir() {
		index.dropIns[scope] = append(index.dropIns[scope], "")
		return nil
	}

	entries, err := imageUnitEntries(image, dir)
	if err != nil {
		return fmt.Errorf("list image drop-ins %s: %w", dir, err)
	}

	for _, child := range entries {
		if !strings.HasSuffix(child.Name(), ".conf") {
			continue
		}

		file := ""
		if child.Type().IsRegular() {
			file = "/" + path.Join(dir, child.Name())
		}

		index.dropIns[scope] = append(index.dropIns[scope], file)
	}

	return nil
}

func imageUnitEntries(image fs.FS, dir string) ([]fs.DirEntry, error) {
	file, err := image.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open image unit directory: %w", err)
	}
	defer func() { _ = file.Close() }()

	reader, ok := file.(fs.ReadDirFile)
	if !ok {
		return nil, fmt.Errorf("image unit path is not a directory: %s", dir)
	}

	const limit = 4096

	var entries []fs.DirEntry
	for len(entries) <= limit {
		batch, err := reader.ReadDir(limit + 1 - len(entries))
		entries = append(entries, batch...)

		if errors.Is(err, io.EOF) && len(entries) <= limit {
			return entries, nil
		}

		if err != nil {
			return nil, fmt.Errorf("read image unit directory: %w", err)
		}

		if len(batch) == 0 {
			return nil, fmt.Errorf("incomplete image unit directory: %s", dir)
		}
	}

	return nil, fmt.Errorf("image unit directory exceeds %d entries: %s", limit, dir)
}

func unitNameScopes(name string) []string {
	scopes := []string{name}
	ext := path.Ext(name)

	prefix := strings.TrimSuffix(name, ext)
	for {
		i := strings.LastIndexByte(prefix, '-')
		if i == -1 {
			return scopes
		}

		scope := prefix[:i+1] + ext
		if scope != name {
			scopes = append(scopes, scope)
		}

		prefix = prefix[:i]
	}
}

func (index imageUnits) hasAliasDropIns(name string) bool {
	for alias, target := range index.aliases {
		for range len(index.aliases) {
			if target == name {
				for _, scope := range unitNameScopes(alias) {
					if len(index.dropIns[scope]) != 0 {
						return true
					}
				}

				break
			}

			target = index.aliases[target]
			if target == "" {
				break
			}
		}
	}

	return false
}

func (index imageUnits) digest(image fs.FS, name, fragment string) ([sha256.Size]byte, bool) {
	if index.hasAliasDropIns(name) {
		return [sha256.Size]byte{}, false
	}

	scopes := append(unitNameScopes(name), path.Ext(name)[1:])
	byName := make(map[string]string)

	for _, scope := range scopes {
		for _, file := range index.dropIns[scope] {
			base := path.Base(file)
			if _, dup := byName[base]; dup || file == "" || strings.ContainsAny(file, " \t\n\r") {
				return [sha256.Size]byte{}, false
			}

			byName[base] = file
		}
	}

	names := slices.Sorted(maps.Keys(byName))
	for i, base := range names {
		names[i] = byName[base]
	}

	props := map[string]string{
		"Id": name, transientProperty: "no", fragmentProperty: fragment,
		sourceProperty: "", dropInProperty: strings.Join(names, " "),
	}
	digest, err := unitDigest(props, func(file string) ([sha256.Size]byte, error) {
		file = strings.TrimPrefix(file, "/")

		info, err := fs.Stat(image, file)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > 1<<20 {
			return [sha256.Size]byte{}, fmt.Errorf("unverified image unit file %s", file)
		}

		body, err := fs.ReadFile(image, file)
		if err != nil {
			return [sha256.Size]byte{}, fmt.Errorf("read image unit file: %w", err)
		}

		return sha256.Sum256(body), nil
	})

	return digest, err == nil
}
