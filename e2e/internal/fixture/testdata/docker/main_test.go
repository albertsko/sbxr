package main

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPollDisconnected(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		events  int16
		err     error
		closed  bool
		wantErr error
	}{
		{"interrupted", unix.POLLHUP, unix.EINTR, false, nil},
		{"failure", 0, unix.EBADF, false, unix.EBADF},
		{"writable", unix.POLLOUT, nil, false, nil},
		{"hangup", unix.POLLHUP, nil, true, nil},
		{"socket error", unix.POLLERR, nil, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			closed, err := pollDisconnected(tt.events, tt.err)
			if closed != tt.closed || !errors.Is(err, tt.wantErr) {
				t.Fatalf("got (%v, %v), want (%v, %v)", closed, err, tt.closed, tt.wantErr)
			}
		})
	}
}
