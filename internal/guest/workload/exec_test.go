package workload

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/albertsko/sbxr/internal/vm"
)

func TestClosedConsoleRejectsResize(t *testing.T) {
	t.Parallel()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	console := &execConsole{file: reader}

	var resizing sync.WaitGroup
	resizing.Go(func() {
		for range 100 {
			_ = console.resize(24, 80)
		}
	})
	console.close()
	resizing.Wait()

	if err := console.resize(40, 100); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("resize after close: %v", err)
	}
}

func TestImageShellUsesConfiguredAccess(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	for name, mode := range map[string]os.FileMode{"bash": 0o700, "sh": 0o755} {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte("shell"), mode); err != nil {
			t.Fatal(err)
		}
	}

	supervisor := New(root, nil)
	supervisor.image = vm.ImageConfig{User: "123:456"}

	shell, err := supervisor.imageShell()
	if err != nil || shell != "/bin/sh" {
		t.Fatalf("non-owner shell: %s %v", shell, err)
	}
}
