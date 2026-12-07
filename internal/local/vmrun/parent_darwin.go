package vmrun

import (
	"fmt"
	"os/exec"
)

func startChild(child *exec.Cmd) (func(), error) {
	if err := child.Start(); err != nil {
		return func() {}, fmt.Errorf("start child: %w", err)
	}

	return func() {}, nil
}
