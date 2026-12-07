package network

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

var (
	dnsWatchers        sync.Map
	dnsChangedCallback = purego.NewCallback(func(store, _, _ uintptr) {
		value, ok := dnsWatchers.Load(store)
		if !ok {
			return
		}

		pending, ok := value.(chan struct{})
		if !ok {
			return
		}

		select {
		case pending <- struct{}{}:
		default:
		}
	})
)

// watchSysDNS joins all notifications before returning. The callback must return promptly.
func watchSysDNS(ctx context.Context, changed func()) error {
	return watchSysDNSDirectory(ctx, "/etc/resolver", changed)
}

func watchSysDNSDirectory(ctx context.Context, directory string, changed func()) error {
	if changed == nil {
		return errors.New("DNS change callback is nil")
	}

	if ctx.Err() != nil {
		return nil
	}

	runtime.LockOSThread()

	defer runtime.UnlockOSThread()

	api, err := openNativeAPI()
	if err != nil {
		return err
	}
	defer func() { _ = api.close() }()

	var (
		setKeys                 func(uintptr, uintptr, uintptr) bool
		createSource            func(uintptr, uintptr, int64) uintptr
		arrayCreate             func(uintptr, *uintptr, int64, uintptr) uintptr
		currentLoop             func() uintptr
		addSource, removeSource func(uintptr, uintptr, uintptr)
		runMode                 func(uintptr, float64, bool) int32
	)

	purego.RegisterLibFunc(&setKeys, api.systemConfiguration, "SCDynamicStoreSetNotificationKeys")
	purego.RegisterLibFunc(&createSource, api.systemConfiguration, "SCDynamicStoreCreateRunLoopSource")
	purego.RegisterLibFunc(&arrayCreate, api.coreFoundation, "CFArrayCreate")
	purego.RegisterLibFunc(&currentLoop, api.coreFoundation, "CFRunLoopGetCurrent")
	purego.RegisterLibFunc(&addSource, api.coreFoundation, "CFRunLoopAddSource")
	purego.RegisterLibFunc(&removeSource, api.coreFoundation, "CFRunLoopRemoveSource")
	purego.RegisterLibFunc(&runMode, api.coreFoundation, "CFRunLoopRunInMode")

	name, err := api.makeString(storeName)
	if err != nil {
		return err
	}
	defer api.cfRelease(name)

	store := api.scDynamicStoreCreate(0, name, dnsChangedCallback, 0)
	if store == 0 {
		return errors.New("create DNS notification store")
	}
	defer api.cfRelease(store)

	pending := make(chan struct{}, 1)

	dnsWatchers.Store(store, pending)
	defer dnsWatchers.Delete(store)

	pattern, err := api.makeString("State:/Network/.*")
	if err != nil {
		return err
	}
	defer api.cfRelease(pattern)

	patterns := arrayCreate(0, &pattern, 1, 0)
	if patterns == 0 {
		return errors.New("create DNS notification patterns")
	}
	defer api.cfRelease(patterns)

	if !setKeys(store, 0, patterns) {
		return errors.New("subscribe to DNS notifications")
	}

	source := createSource(0, store, 0)
	if source == 0 {
		return errors.New("create DNS notification source")
	}
	defer api.cfRelease(source)

	mode, err := api.makeString("kCFRunLoopDefaultMode")
	if err != nil {
		return err
	}
	defer api.cfRelease(mode)

	loop := currentLoop()

	addSource(loop, source, mode)
	defer removeSource(loop, source, mode)

	queue, err := unix.Kqueue()
	if err != nil {
		return fmt.Errorf("open DNS file notifications: %w", err)
	}
	defer func() { _ = unix.Close(queue) }()

	routeFD, err := watchDNSRoutes(queue)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(routeFD) }()

	var files []int
	defer func() {
		for _, fd := range files {
			_ = unix.Close(fd)
		}
	}()

	if err := watchResolverFiles(queue, directory, &files); err != nil {
		return err
	}

	changed()

	for ctx.Err() == nil {
		if result := runMode(mode, 0.1, true); result == 1 || result == 2 {
			return errors.New("DNS notification source stopped")
		}

		updated, err := pollDNSChanges(ctx, queue, routeFD, directory, &files)
		if ctx.Err() != nil {
			return nil
		}

		if err != nil {
			return err
		}

		select {
		case <-pending:
			updated = true
		default:
		}

		if updated && ctx.Err() == nil {
			changed()
		}
	}

	return nil
}

func watchResolverFiles(queue int, directory string, files *[]int) error {
	for _, fd := range *files {
		_ = unix.Close(fd)
	}

	*files = nil
	// Arm directory notifications before enumeration so concurrent file creation is not lost.
	for _, path := range []string{filepath.Dir(directory), directory} {
		if err := watchResolverPath(queue, path, files); err != nil {
			return err
		}
	}

	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("list watched resolvers: %w", err)
	}

	for _, entry := range entries {
		if err := watchResolverPath(queue, filepath.Join(directory, entry.Name()), files); err != nil {
			return err
		}
	}

	return nil
}

func watchResolverPath(queue int, path string, files *[]int) error {
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("open watched resolver: %w", err)
	}

	*files = append(*files, fd)
	event := unix.Kevent_t{}
	unix.SetKevent(&event, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)

	event.Fflags = unix.NOTE_WRITE | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_ATTRIB | unix.NOTE_REVOKE
	if _, err := unix.Kevent(queue, []unix.Kevent_t{event}, nil, nil); err != nil {
		return fmt.Errorf("watch resolver: %w", err)
	}

	return nil
}

func dnsRouteChanged(wire []byte) (bool, error) {
	messages, err := route.ParseRIB(unix.NET_RT_DUMP, wire)
	if err != nil {
		return false, fmt.Errorf("parse route notification: %w", err)
	}

	for _, message := range messages {
		switch message := message.(type) {
		case *route.RouteMessage:
			if message.Type == unix.RTM_ADD || message.Type == unix.RTM_DELETE || message.Type == unix.RTM_CHANGE {
				return true, nil
			}
		case *route.InterfaceMessage, *route.InterfaceAddrMessage:
			return true, nil
		}
	}

	return false, nil
}

func watchDNSRoutes(queue int) (int, error) {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, unix.AF_UNSPEC)
	if err != nil {
		return -1, fmt.Errorf("open route notifications: %w", err)
	}

	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("set route notifications nonblocking: %w", err)
	}

	event := unix.Kevent_t{}
	unix.SetKevent(&event, fd, unix.EVFILT_READ, unix.EV_ADD)

	if _, err := unix.Kevent(queue, []unix.Kevent_t{event}, nil, nil); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("watch route changes: %w", err)
	}

	return fd, nil
}

func pollDNSChanges(ctx context.Context, queue, routeFD int, directory string, files *[]int) (bool, error) {
	events := make([]unix.Kevent_t, 16)
	changed, filesChanged := false, false

	for {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("poll DNS changes: %w", err)
		}

		n, err := unix.Kevent(queue, nil, events, &unix.Timespec{})
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if err != nil {
			return false, fmt.Errorf("read DNS notifications: %w", err)
		}

		if n == 0 {
			break
		}

		for _, event := range events[:n] {
			if event.Filter != unix.EVFILT_READ {
				filesChanged = true
				continue
			}

			updated, err := drainDNSRoutes(ctx, routeFD)
			if err != nil {
				return false, err
			}

			changed = changed || updated
		}
	}

	if filesChanged {
		return true, watchResolverFiles(queue, directory, files)
	}

	return changed, nil
}

func drainDNSRoutes(ctx context.Context, fd int) (bool, error) {
	wire := make([]byte, 8192)
	changed := false

	for {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("poll DNS changes: %w", err)
		}

		count, err := unix.Read(fd, wire)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if errors.Is(err, unix.EAGAIN) {
			return changed, nil
		}

		if err != nil {
			return false, fmt.Errorf("read route notification: %w", err)
		}

		if count == 0 {
			return false, errors.New("DNS route notification socket closed")
		}

		updated, err := dnsRouteChanged(wire[:count])
		if err != nil {
			return false, err
		}

		changed = changed || updated
	}
}
