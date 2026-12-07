//go:build !linux

package workload

import (
	"context"
	"errors"
	"os"

	"github.com/albertsko/sbxr/internal/proto"
)

// Exec requires the Linux OCI runtime.
func (s *Supervisor) Exec(context.Context, proto.ExecRequest, []*os.File) (*Execution, error) {
	return nil, errors.New("exec requires Linux")
}

func (s *Supervisor) sweepExecResources(context.Context, func(string) bool, string, string, string) error {
	return nil
}
