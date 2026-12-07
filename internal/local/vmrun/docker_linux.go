package vmrun

import (
	"errors"

	"golang.org/x/sys/unix"
)

func dockerClientClosed(fd uintptr) bool {
	// #nosec G115 -- Unix file descriptors fit signed 32-bit integers.
	descriptors := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT, Revents: 0}}
	_, err := unix.Poll(descriptors, 0)

	return (err != nil && !errors.Is(err, unix.EINTR)) ||
		descriptors[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
}
