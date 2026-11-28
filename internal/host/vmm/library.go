//go:build darwin || linux

package vmm

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/ebitengine/purego"
)

const expectedLibkrunVersion = "1.19.8"

type library struct {
	path    string
	handle  uintptr
	symbols symbols
}

func load(libDir string) (*library, error) {
	if !filepath.IsAbs(libDir) {
		return nil, errors.New("libkrun directory must be an absolute path")
	}

	path := filepath.Join(libDir, libraryFilename)

	handle, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("load libkrun %s (expected version %s): %w", path, expectedLibkrunVersion, err)
	}

	api, err := bindSymbols(handle)
	if err != nil {
		return nil, errors.Join(err, purego.Dlclose(handle))
	}

	return &library{path: path, handle: handle, symbols: api}, nil
}

func (lib *library) close() error {
	if lib == nil || lib.handle == 0 {
		return nil
	}

	handle := lib.handle
	lib.handle = 0

	if err := purego.Dlclose(handle); err != nil {
		return fmt.Errorf("close libkrun %s: %w", lib.path, err)
	}

	return nil
}

func bindSymbols(handle uintptr) (symbols, error) {
	fields := requiredSymbolFields(runtimeGOOS)
	addresses := make(map[int]uintptr, len(fields))
	missing := make([]string, 0)

	for _, field := range fields {
		address, err := purego.Dlsym(handle, field.name)
		if err != nil {
			missing = append(missing, field.name)
			continue
		}

		addresses[field.index] = address
	}

	if len(missing) > 0 {
		slices.Sort(missing)
		return symbols{}, missingSymbolsError(missing)
	}

	var api symbols

	value := reflect.ValueOf(&api).Elem()
	for _, field := range fields {
		purego.RegisterFunc(value.Field(field.index).Addr().Interface(), addresses[field.index])
	}

	return api, nil
}

func missingSymbolsError(missing []string) error {
	return fmt.Errorf(
		"libkrun is missing required symbols for expected version %s: %v",
		expectedLibkrunVersion,
		missing,
	)
}
