package workload

import (
	"errors"
	"fmt"
	"os"
)

func (c *Children) openRoot(pid int, registration <-chan ChildExit, path string) (*os.File, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if registration == nil || c.waiting[pid] != registration {
		return nil, errors.New("workload unavailable")
	}

	root, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open live workload root: %w", err)
	}

	return root, nil
}
