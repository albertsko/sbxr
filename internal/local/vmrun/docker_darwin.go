package vmrun

import (
	"errors"

	"golang.org/x/sys/unix"
)

func dockerClientClosed(fd uintptr) bool {
	queue, err := unix.Kqueue()
	if err != nil {
		return true
	}
	defer func() { _ = unix.Close(queue) }()
	// Read EOF also occurs on CloseWrite. Only write-filter EOF means the peer no longer accepts responses.
	changes := []unix.Kevent_t{
		{
			Ident:  uint64(fd),
			Filter: unix.EVFILT_WRITE,
			Flags:  unix.EV_ADD | unix.EV_ENABLE,
			Fflags: 0,
			Data:   0,
			Udata:  nil,
		},
	}
	events := make([]unix.Kevent_t, 1)
	n, err := unix.Kevent(queue, changes, events, &unix.Timespec{})

	return (err != nil && !errors.Is(err, unix.EINTR)) || n > 0 && events[0].Flags&(unix.EV_EOF|unix.EV_ERROR) != 0
}
