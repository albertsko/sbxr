package e2e

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func testShellResize(t *testing.T) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	const launch = `stty rows 33 cols 95 -echo && ln -s "$(tty)" "$SBXR_TEST_TTY"` +
		` && exec "$SBXR_TEST_SHELL_BINARY" host shell "$SBXR_TEST_SHELL_HOST"`

	cmd := scriptShellCommand(ctx, e2eSuite.primaryHost, launch)
	tty := filepath.Join(t.TempDir(), "tty")
	cmd.Env = append(cmd.Env, "SBXR_TEST_TTY="+tty)

	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	waited := false
	defer func() {
		if !waited {
			cancel()

			_ = cmd.Wait()
		}
	}()

	// Only guest output contains the literal delimiters, never echoed shell input.
	const probe = `size() { printf '\036SIZE=%s\037\n' "$(stty size)"; }
size
for want in '41 103' '57 119'; do
  until [ "$(stty size)" = "$want" ]; do sleep 0.05; done
  size
done
exit
`
	if _, err := io.WriteString(input, probe); err != nil {
		t.Fatal(err)
	}

	scanner := bufio.NewScanner(output)
	awaitSize := func(want string) {
		t.Helper()

		for scanner.Scan() {
			_, rest, ok := strings.Cut(scanner.Text(), "\x1eSIZE=")
			if !ok {
				continue
			}

			got, _, ok := strings.Cut(rest, "\x1f")
			if !ok || got != want {
				t.Fatalf("guest PTY size %q, want %q", got, want)
			}

			return
		}

		t.Fatalf("guest did not report size %q (scan: %v, context: %v)", want, scanner.Err(), ctx.Err())
	}

	awaitSize("33 95")

	terminal, err := os.OpenFile(tty, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()

	resize := func(rows, columns uint16) {
		t.Helper()

		size := unix.Winsize{Row: rows, Col: columns, Xpixel: 0, Ypixel: 0}
		if err := unix.IoctlSetWinsize(int(terminal.Fd()), unix.TIOCSWINSZ, &size); err != nil {
			t.Fatal(err)
		}
	}
	resize(41, 103)
	awaitSize("41 103")

	for rows := uint16(42); rows < 57; rows++ {
		resize(rows, 107)
	}

	resize(57, 119)
	awaitSize("57 119")

	for scanner.Scan() {
	}

	waited = true

	if err := cmd.Wait(); err != nil {
		t.Fatalf("shell did not exit cleanly: %v", err)
	}
}
