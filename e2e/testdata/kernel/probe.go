//go:build linux

// Standalone native fixture. It needs neither a shell utility nor a libc in the container.
package main

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

func main() {
	if len(os.Args) == 1 {
		fmt.Println(runtime.GOARCH)
		return
	}
	const (
		query           = 0xffffffff
		addrNoRandomize = 0x0040000
	)
	current, _, errno := syscall.Syscall(syscall.SYS_PERSONALITY, query, 0, 0)
	if errno != 0 {
		fmt.Fprintln(os.Stderr, "query personality:", errno)
		os.Exit(1)
	}
	_, _, errno = syscall.Syscall(syscall.SYS_PERSONALITY, current|addrNoRandomize, 0, 0)
	if errno != syscall.EPERM {
		fmt.Fprintln(os.Stderr, "expected EPERM from Docker's personality argument filter, got:", errno)
		os.Exit(1)
	}
}
