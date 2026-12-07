package vmrun

import (
	"os/exec"
	"runtime"
)

func startChild(child *exec.Cmd) (func(), error) {
	started := make(chan error, 1)
	released := make(chan struct{})

	go func() {
		runtime.LockOSThread()

		defer runtime.UnlockOSThread()

		started <- child.Start()

		<-released
	}()

	return func() { close(released) }, <-started
}
