package workload

import (
	"testing"
)

func TestWorkloadRootRejectsReusedPID(t *testing.T) {
	t.Parallel()

	original := make(chan ChildExit, 1)
	children := &Children{waiting: map[int]chan ChildExit{42: original}}
	root := t.TempDir()

	file, err := children.openRoot(42, original, root)
	if err != nil {
		t.Fatal(err)
	}

	_ = file.Close()
	children.waiting[42] = make(chan ChildExit, 1)

	file, err = children.openRoot(42, original, root)
	if err == nil {
		_ = file.Close()

		t.Fatal("root lookup accepted a different registration for the same PID")
	}
}
