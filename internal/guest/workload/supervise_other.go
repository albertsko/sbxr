//go:build !linux

package workload

import (
	"context"
	"errors"
)

func (s *Supervisor) launch(context.Context, []byte) error {
	return errors.New("crun workloads require Linux")
}
func (s *Supervisor) stop(context.Context) error { return nil }
