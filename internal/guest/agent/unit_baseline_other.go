//go:build !linux

package agent

import (
	"context"
	"crypto/sha256"
	"errors"
)

func readImageBaseline(context.Context, string) (map[string][sha256.Size]byte, error) {
	return nil, errors.New("the unit image baseline requires Linux")
}
