// Package backupexclude sets and verifies Time Machine exclusions.
package backupexclude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ebitengine/purego"
)

const (
	coreFoundationPath = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	coreServicesPath   = "/System/Library/Frameworks/CoreServices.framework/CoreServices"
)

// Exclude sets and verifies a sticky Time Machine exclusion.
func Exclude(ctx context.Context, path string) (err error) {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("exclude private CA directory from Time Machine: %w", err)
	}

	if err := validateDirectory(path); err != nil {
		return err
	}

	api, err := openNativeAPI()
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, api.close())
	}()

	pathBytes := []byte(path)

	url := api.cfURLCreateFromFileSystemRepresentation(0, &pathBytes[0], int64(len(pathBytes)), true)
	if url == 0 {
		return errors.New("create private CA directory URL for Time Machine exclusion")
	}
	defer api.cfRelease(url)

	if api.csBackupIsItemExcluded(url, 0) {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("exclude private CA directory from Time Machine: %w", err)
	}

	// Sticky exclusions follow the directory, matching tmutil addexclusion without -p.
	if status := api.csBackupSetItemExcluded(url, true, false); status != 0 {
		return fmt.Errorf("exclude private CA directory from Time Machine: OSStatus %d", status)
	}

	if !api.csBackupIsItemExcluded(url, 0) {
		return errors.New("private CA directory is not excluded from Time Machine")
	}

	return nil
}

type nativeAPI struct {
	coreFoundation uintptr
	coreServices   uintptr

	cfURLCreateFromFileSystemRepresentation func(uintptr, *byte, int64, bool) uintptr
	cfRelease                               func(uintptr)
	csBackupIsItemExcluded                  func(uintptr, uintptr) bool
	csBackupSetItemExcluded                 func(uintptr, bool, bool) int32
}

func openNativeAPI() (*nativeAPI, error) {
	coreFoundation, err := purego.Dlopen(coreFoundationPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("load CoreFoundation for backup exclusion: %w", err)
	}

	coreServices, err := purego.Dlopen(coreServicesPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("load CoreServices for backup exclusion: %w", err),
			purego.Dlclose(coreFoundation),
		)
	}

	api := new(nativeAPI)
	api.coreFoundation = coreFoundation
	api.coreServices = coreServices

	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{coreFoundation, "CFURLCreateFromFileSystemRepresentation", &api.cfURLCreateFromFileSystemRepresentation},
		{coreFoundation, "CFRelease", &api.cfRelease},
		{coreServices, "CSBackupIsItemExcluded", &api.csBackupIsItemExcluded},
		{coreServices, "CSBackupSetItemExcluded", &api.csBackupSetItemExcluded},
	}
	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("load backup exclusion symbol %s: %w", binding.name, err),
				api.close(),
			)
		}

		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func (api *nativeAPI) close() error {
	return errors.Join(
		purego.Dlclose(api.coreServices),
		purego.Dlclose(api.coreFoundation),
	)
}

func validateDirectory(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("backup exclusion path must be absolute")
	}

	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect backup exclusion path: %w", err)
	}

	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("backup exclusion path is not a real directory")
	}

	return nil
}
