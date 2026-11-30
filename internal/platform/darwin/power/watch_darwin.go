package power

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/ebitengine/purego"
)

const (
	coreFoundationPath   = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	ioKitPath            = "/System/Library/Frameworks/IOKit.framework/IOKit"
	defaultRunLoopMode   = "kCFRunLoopDefaultMode"
	cfStringEncodingUTF8 = uint32(0x08000100)

	kIOMessageCanSystemSleep     = uint32(0xe0000270)
	kIOMessageSystemWillSleep    = uint32(0xe0000280)
	kIOMessageSystemHasPoweredOn = uint32(0xe0000300)

	nativeEventQueueSize = 8
)

var (
	powerCallbackPointer = sync.OnceValue(func() uintptr {
		return purego.NewCallback(deliverPowerMessage)
	})
	powerCallbacks = callbackRegistry{
		mu:       sync.RWMutex{},
		next:     0,
		handlers: make(map[uintptr]*callbackState),
	}
)

// Watch observes physical-host suspend and resume until ctx is canceled.
//
// The callback runs outside the native IOKit callback and must return promptly.
// Watch returns after it has released every native resource.
func Watch(ctx context.Context, onEvent func(Event)) error {
	if onEvent == nil {
		return errors.New("power event callback is nil")
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("watch power events: %w", err)
	}

	runtime.LockOSThread()

	defer runtime.UnlockOSThread()

	api, err := openNativeAPI()
	if err != nil {
		return err
	}

	registration, err := api.register()
	if err != nil {
		return errors.Join(err, api.close())
	}

	dispatchCtx, cancelDispatch := context.WithCancel(context.WithoutCancel(ctx))
	dispatchDone := make(chan struct{})

	go dispatch(dispatchCtx, registration.state, onEvent, dispatchDone)

	registration.state.enqueue(EventRefresh)

	runLoopDone := make(chan struct{})
	stopperDone := make(chan struct{})

	go stopRunLoop(ctx, api, registration.runLoop, runLoopDone, stopperDone)

	api.cfRunLoopRun()
	close(runLoopDone)
	<-stopperDone

	cleanupErr := errors.Join(registration.close(), api.close())

	cancelDispatch()
	<-dispatchDone

	if ctx.Err() != nil {
		return cleanupErr
	}

	return errors.Join(errors.New("macOS power notification run loop stopped"), cleanupErr)
}

type nativeAPI struct {
	coreFoundation uintptr
	ioKit          uintptr

	cfRunLoopGetCurrent                func() uintptr
	cfRunLoopRun                       func()
	cfRunLoopStop                      func(uintptr)
	cfRunLoopAddSource                 func(uintptr, uintptr, uintptr)
	cfRunLoopRemoveSource              func(uintptr, uintptr, uintptr)
	cfStringCreateWithCString          func(uintptr, string, uint32) uintptr
	cfRelease                          func(uintptr)
	ioRegisterForSystemPower           func(uintptr, *uintptr, uintptr, *uint32) uint32
	ioNotificationPortGetRunLoopSource func(uintptr) uintptr
	ioDeregisterForSystemPower         func(*uint32) int32
	ioAllowPowerChange                 func(uint32, uintptr) int32
	ioNotificationPortDestroy          func(uintptr)
	ioServiceClose                     func(uint32) int32
}

type registration struct {
	api          *nativeAPI
	callbackID   uintptr
	connection   uint32
	port         uintptr
	notifier     uint32
	runLoop      uintptr
	source       uintptr
	defaultMode  uintptr
	state        *callbackState
	sourceAdded  bool
	deregistered bool
}

type callbackState struct {
	allowPowerChange func(uint32, uintptr) int32
	connection       uint32
	events           chan Event
	coverageLost     atomic.Bool
}

type callbackRegistry struct {
	mu       sync.RWMutex
	next     uintptr
	handlers map[uintptr]*callbackState
}

type messageAction struct {
	event       Event
	emit        bool
	acknowledge bool
}

func openNativeAPI() (*nativeAPI, error) {
	coreFoundation, err := purego.Dlopen(
		coreFoundationPath,
		purego.RTLD_NOW|purego.RTLD_LOCAL,
	)
	if err != nil {
		return nil, fmt.Errorf("load CoreFoundation at %s: %w", coreFoundationPath, err)
	}

	ioKit, err := purego.Dlopen(ioKitPath, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("load IOKit at %s: %w", ioKitPath, err),
			purego.Dlclose(coreFoundation),
		)
	}

	api := &nativeAPI{
		coreFoundation:                     coreFoundation,
		ioKit:                              ioKit,
		cfRunLoopGetCurrent:                nil,
		cfRunLoopRun:                       nil,
		cfRunLoopStop:                      nil,
		cfRunLoopAddSource:                 nil,
		cfRunLoopRemoveSource:              nil,
		cfStringCreateWithCString:          nil,
		cfRelease:                          nil,
		ioRegisterForSystemPower:           nil,
		ioNotificationPortGetRunLoopSource: nil,
		ioDeregisterForSystemPower:         nil,
		ioAllowPowerChange:                 nil,
		ioNotificationPortDestroy:          nil,
		ioServiceClose:                     nil,
	}
	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{coreFoundation, "CFRunLoopGetCurrent", &api.cfRunLoopGetCurrent},
		{coreFoundation, "CFRunLoopRun", &api.cfRunLoopRun},
		{coreFoundation, "CFRunLoopStop", &api.cfRunLoopStop},
		{coreFoundation, "CFRunLoopAddSource", &api.cfRunLoopAddSource},
		{coreFoundation, "CFRunLoopRemoveSource", &api.cfRunLoopRemoveSource},
		{coreFoundation, "CFStringCreateWithCString", &api.cfStringCreateWithCString},
		{coreFoundation, "CFRelease", &api.cfRelease},
		{ioKit, "IORegisterForSystemPower", &api.ioRegisterForSystemPower},
		{
			ioKit,
			"IONotificationPortGetRunLoopSource",
			&api.ioNotificationPortGetRunLoopSource,
		},
		{ioKit, "IODeregisterForSystemPower", &api.ioDeregisterForSystemPower},
		{ioKit, "IOAllowPowerChange", &api.ioAllowPowerChange},
		{ioKit, "IONotificationPortDestroy", &api.ioNotificationPortDestroy},
		{ioKit, "IOServiceClose", &api.ioServiceClose},
	}

	for _, binding := range bindings {
		address, err := purego.Dlsym(binding.handle, binding.name)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("load native power symbol %s: %w", binding.name, err),
				api.close(),
			)
		}

		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func (api *nativeAPI) register() (*registration, error) {
	defaultMode := api.cfStringCreateWithCString(
		0,
		defaultRunLoopMode,
		cfStringEncodingUTF8,
	)
	if defaultMode == 0 {
		return nil, errors.New("create default CFRunLoop mode")
	}

	state := &callbackState{
		allowPowerChange: api.ioAllowPowerChange,
		connection:       0,
		events:           make(chan Event, nativeEventQueueSize),
		coverageLost:     atomic.Bool{},
	}

	callbackID, err := powerCallbacks.add(state)
	if err != nil {
		api.cfRelease(defaultMode)

		return nil, err
	}

	registration := &registration{
		api:          api,
		callbackID:   callbackID,
		connection:   0,
		port:         0,
		notifier:     0,
		runLoop:      0,
		source:       0,
		defaultMode:  defaultMode,
		state:        state,
		sourceAdded:  false,
		deregistered: false,
	}

	registration.connection = api.ioRegisterForSystemPower(
		callbackID,
		&registration.port,
		powerCallbackPointer(),
		&registration.notifier,
	)
	if registration.connection == 0 ||
		registration.port == 0 ||
		registration.notifier == 0 {
		return nil, errors.Join(
			errors.New("IORegisterForSystemPower returned an incomplete registration"),
			registration.close(),
		)
	}

	registration.state.connection = registration.connection

	registration.source = api.ioNotificationPortGetRunLoopSource(registration.port)
	if registration.source == 0 {
		return nil, errors.Join(
			errors.New("IONotificationPortGetRunLoopSource returned nil"),
			registration.close(),
		)
	}

	registration.runLoop = api.cfRunLoopGetCurrent()
	if registration.runLoop == 0 {
		return nil, errors.Join(
			errors.New("CFRunLoopGetCurrent returned nil"),
			registration.close(),
		)
	}

	api.cfRunLoopAddSource(registration.runLoop, registration.source, registration.defaultMode)
	registration.sourceAdded = true

	return registration, nil
}

func (registration *registration) close() error {
	if registration.sourceAdded {
		registration.api.cfRunLoopRemoveSource(
			registration.runLoop,
			registration.source,
			registration.defaultMode,
		)
		registration.sourceAdded = false
	}

	var errs []error

	if registration.notifier != 0 && !registration.deregistered {
		code := registration.api.ioDeregisterForSystemPower(&registration.notifier)
		if code != 0 {
			errs = append(errs, nativeError("IODeregisterForSystemPower", code))
		}

		registration.deregistered = true
	}

	if registration.connection != 0 {
		code := registration.api.ioServiceClose(registration.connection)
		if code != 0 {
			errs = append(errs, nativeError("IOServiceClose", code))
		}

		registration.connection = 0
	}

	if registration.port != 0 {
		registration.api.ioNotificationPortDestroy(registration.port)
		registration.port = 0
	}

	if registration.callbackID != 0 {
		powerCallbacks.remove(registration.callbackID)
		registration.callbackID = 0
	}

	if registration.defaultMode != 0 {
		registration.api.cfRelease(registration.defaultMode)
		registration.defaultMode = 0
	}

	return errors.Join(errs...)
}

func (api *nativeAPI) close() error {
	return errors.Join(
		purego.Dlclose(api.ioKit),
		purego.Dlclose(api.coreFoundation),
	)
}

func (registry *callbackRegistry) add(state *callbackState) (uintptr, error) {
	registry.mu.Lock()
	defer registry.mu.Unlock()

	if registry.next == math.MaxUint {
		return 0, errors.New("macOS power callback identifiers are exhausted")
	}

	registry.next++
	registry.handlers[registry.next] = state

	return registry.next, nil
}

func (registry *callbackRegistry) lookup(id uintptr) *callbackState {
	registry.mu.RLock()
	defer registry.mu.RUnlock()

	return registry.handlers[id]
}

func (registry *callbackRegistry) remove(id uintptr) {
	registry.mu.Lock()
	defer registry.mu.Unlock()

	delete(registry.handlers, id)
}

func deliverPowerMessage(refcon uintptr, _ uint32, messageType uint32, argument uintptr) {
	state := powerCallbacks.lookup(refcon)
	if state == nil {
		return
	}

	state.handle(messageType, argument)
}

func (state *callbackState) handle(messageType uint32, argument uintptr) {
	action := classifyMessage(messageType)
	if action.acknowledge && state.allowPowerChange(state.connection, argument) != 0 {
		state.enqueue(EventCoverageLost)
	}

	if action.emit {
		state.enqueue(action.event)
	}
}

func (state *callbackState) enqueue(event Event) {
	select {
	case state.events <- event:
	default:
		state.coverageLost.Store(true)
	}
}

func classifyMessage(messageType uint32) messageAction {
	switch messageType {
	case kIOMessageCanSystemSleep:
		return messageAction{
			event:       0,
			emit:        false,
			acknowledge: true,
		}
	case kIOMessageSystemWillSleep:
		return messageAction{
			event:       EventSuspend,
			emit:        true,
			acknowledge: true,
		}
	case kIOMessageSystemHasPoweredOn:
		return messageAction{
			event:       EventResume,
			emit:        true,
			acknowledge: false,
		}
	default:
		return messageAction{}
	}
}

func dispatch(
	ctx context.Context,
	state *callbackState,
	onEvent func(Event),
	done chan<- struct{},
) {
	defer close(done)

	for {
		select {
		case <-ctx.Done():
			return
		case event := <-state.events:
			onEvent(event)

			if state.coverageLost.Swap(false) {
				onEvent(EventCoverageLost)
			}
		}
	}
}

func stopRunLoop(
	ctx context.Context,
	api *nativeAPI,
	runLoop uintptr,
	runLoopDone <-chan struct{},
	done chan<- struct{},
) {
	defer close(done)

	select {
	case <-ctx.Done():
		api.cfRunLoopStop(runLoop)
	case <-runLoopDone:
	}
}

func nativeError(operation string, code int32) error {
	return fmt.Errorf("%s failed with IOKit code %#x", operation, code)
}
