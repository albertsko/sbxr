package power

import "unsafe"

func runtimePointer(value uintptr) unsafe.Pointer {
	// Dlsym returns the stable address of a loaded global symbol.
	return unsafe.Pointer(value) //nolint:govet // The native symbol address must become a pointer to read the value.
}
