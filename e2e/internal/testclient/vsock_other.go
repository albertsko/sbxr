//go:build !linux

package testclient

import (
	"context"
	"errors"
)

func connectVsock(context.Context, uint32, uint32) error {
	return errors.New("vsock client requires Linux")
}
