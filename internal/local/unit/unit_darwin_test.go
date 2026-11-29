//go:build darwin

package unit

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLaunchdPlistLifetimeSettings(t *testing.T) {
	t.Parallel()

	executable := filepath.Join(t.TempDir(), "sbxr & tools", "bin", "sbxr")
	if err := os.MkdirAll(filepath.Dir(executable), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(executable, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	manager, err := New(Options{
		Executable: executable,
		Home:       t.TempDir(),
		ConfigHome: filepath.Join(t.TempDir(), "config"),
		StateHome:  filepath.Join(t.TempDir(), "state"),
		Label:      "dev.sbxr.test",
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	plist := manager.launchdPlist()
	if err := xml.NewDecoder(bytes.NewReader(plist)).Decode(new(any)); err != nil {
		t.Fatalf("launchd plist is not XML: %v\n%s", err, plist)
	}

	for _, required := range []string{
		"<key>SuccessfulExit</key>\n<false/>",
		"<key>AbandonProcessGroup</key>\n<true/>",
		"<key>ExitTimeOut</key>\n<integer>30</integer>",
		"<key>Umask</key>\n<integer>63</integer>",
		"sbxr &amp; tools/bin/sbxr",
	} {
		if !strings.Contains(string(plist), required) {
			t.Errorf("launchd plist lacks %q:\n%s", required, plist)
		}
	}
}

func TestBootoutDeadline(t *testing.T) {
	t.Parallel()

	manager := &Manager{label: "dev.sbxr.deadline"}

	var commandArgs []string

	// A nonexistent launchd label fails immediately, so it cannot exercise the --wait deadline.
	err := manager.bootoutWithTimeout(t.Context(), time.Nanosecond, func(ctx context.Context, args ...string) error {
		commandArgs = slices.Clone(args)

		<-ctx.Done()

		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bootout error = %v, want context deadline exceeded", err)
	}

	expectedArgs := []string{"bootout", "--wait", manager.service()}
	if !slices.Equal(commandArgs, expectedArgs) {
		t.Errorf("launchctl args = %q, want %q", commandArgs, expectedArgs)
	}

	for _, required := range []string{manager.service(), "daemon did not exit"} {
		if !strings.Contains(err.Error(), required) {
			t.Errorf("bootout error lacks %q: %v", required, err)
		}
	}
}
