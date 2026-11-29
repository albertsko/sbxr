//go:build !linux

package agent

import (
	"context"
	"errors"
)

func enginePeerCount(context.Context, string) (uint32, error) {
	return 0, errors.ErrUnsupported
}
