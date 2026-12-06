package quickstart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestOfflineRestartRejectsPull(t *testing.T) {
	t.Parallel()

	for _, pull := range []bool{false, true} {
		t.Run(map[bool]string{false: "cached", true: "requires-pull"}[pull], func(t *testing.T) {
			t.Parallel()

			prefix := t.TempDir()

			bin := filepath.Join(prefix, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}

			unit := filepath.Join(prefix, "c", "systemd", "user", "sbxr.service")
			body := "[Service]\nExecStart=/release/sbxr __daemon\n"

			if runtime.GOOS == darwin {
				unit = filepath.Join(prefix, "h", "Library", "LaunchAgents", "dev.sbxr.daemon.plist")
				body = "<plist><dict><key>EnvironmentVariables</key>\n<dict>\n</dict></dict></plist>"
			}

			if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(unit, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			for _, name := range []string{"launchctl", "systemctl"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			docker := "#!/bin/sh\nset -eu\n"

			if pull {
				registry := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(registry.Close)
				// Exercise a real HTTPS request with the proxy installed in the runtime's unit.
				docker += "proxy=$(grep -o 'http://127.0.0.1:[0-9]*' '" + unit + "' | head -1 || true)\n"
				docker += "HTTPS_PROXY=\"$proxy\" NO_PROXY= curl --noproxy '' --insecure " +
					"--silent --show-error --max-time 2 " +
					registry.URL + "/v2/\n"
			}

			docker += "echo ready\n"
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0o700); err != nil {
				t.Fatal(err)
			}

			r := runner{env: Env{Prefix: prefix}, token: processTestToken, vars: map[string]string{
				"PATH": bin + ":" + os.Getenv("PATH"), //nolint:goconst // Standard environment name.
			}}
			if pull {
				if _, err := r.command(t.Context(), true, "docker", "info"); err != nil {
					t.Fatalf("online control pull failed: %v", err)
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			err := r.restartOffline(ctx)
			if (err != nil) != pull {
				t.Fatalf("restart error = %v, needs pull = %v", err, pull)
			}
		})
	}
}
