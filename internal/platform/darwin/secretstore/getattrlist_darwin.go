package secretstore

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// This file binds getattrlist(2) through libSystem, the supported macOS system call interface.
// golang.org/x/sys/unix has no wrapper, and sbxr builds without cgo, so it uses the same
// trampoline pattern as x/sys/unix: a dynamic import, an assembly trampoline per architecture,
// and the runtime's libc call path behind syscall.syscall6.

// The uintptr arguments are converted pointers. uintptrescapes keeps their objects alive until the call returns.
//
//go:linkname syscallSyscall6 syscall.syscall6
//go:uintptrescapes
func syscallSyscall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (r1, r2 uintptr, err syscall.Errno)

// libcGetattrlistTrampolineAddr is set by the assembly trampoline.
var libcGetattrlistTrampolineAddr uintptr

//go:cgo_import_dynamic libc_getattrlist getattrlist "/usr/lib/libSystem.B.dylib"

func getattrlist(path *byte, request *unix.Attrlist, reply []byte, options uint32) error {
	_, _, errno := syscallSyscall6(
		libcGetattrlistTrampolineAddr,
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(request)),
		uintptr(unsafe.Pointer(unsafe.SliceData(reply))),
		uintptr(len(reply)),
		uintptr(options),
		0,
	)
	if errno != 0 {
		return errno
	}

	return nil
}
