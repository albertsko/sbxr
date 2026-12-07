#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.."
repo=$PWD
temp=$(mktemp -d)
trap 'rm -rf -- "$temp"' EXIT
mkdir -p "$temp/shim" "$temp/release/bin"
cat >"$temp/shim/uname" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$FIXTURE_OS"
SH
chmod +x "$temp/shim/uname"
cat >"$temp/cli.go" <<'GO'
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

func main() {
	args := os.Args[1:]
	log, err := os.OpenFile(os.Getenv("FIXTURE_SMOKE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	defer log.Close()
	fmt.Fprintln(log, strings.Join(args, " "))
	if args[0] == "__daemon" {
		run := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "sbxr")
		if os.Getenv("FIXTURE_OS") == "Darwin" {
			run = filepath.Join(os.Getenv("HOME"), ".sbxr", "run")
		}
		if err := os.MkdirAll(run, 0700); err != nil {
			panic(err)
		}
		listener, err := net.Listen("unix", filepath.Join(run, "daemon.sock"))
		if err != nil {
			panic(err)
		}
		defer listener.Close()
		done := make(chan os.Signal, 1)
		signal.Notify(done, syscall.SIGTERM)
		<-done
		fmt.Fprintln(log, "daemon exited")
		return
	}
	config := filepath.Join(os.Getenv("XDG_STATE_HOME"), "sbxr", "vms", "release-smoke", "vm.json")
	switch args[1] {
	case "create":
		if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
			panic(err)
		}
		payload := []byte(`{"image":{"config":{"cmd":["sh"],"entrypoint":null}}}`)
		if err := os.WriteFile(config, payload, 0600); err != nil {
			panic(err)
		}
	case "start":
		data, err := os.ReadFile(config)
		if err != nil {
			panic(err)
		}
		var value struct {
			Image struct {
				Config struct{ Cmd, Entrypoint []string }
			}
		}
		if err := json.Unmarshal(data, &value); err != nil {
			panic(err)
		}
		if strings.Join(value.Image.Config.Cmd, " ") != "sleep infinity" || len(value.Image.Config.Entrypoint) != 0 {
			panic("smoke workload not configured")
		}
	case "exec":
		if os.Getenv("FIXTURE_EXEC_FAIL") == "1" {
			os.Exit(1)
		}
		fmt.Print("release-smoke")
	}
}
GO
go build -o "$temp/release/bin/sbxr" "$temp/cli.go"
for platform in Darwin Linux; do
	export FIXTURE_OS=$platform FIXTURE_SMOKE_LOG=$temp/$platform.log
	PATH="$temp/shim:$PATH" bash "$repo/scripts/ci/release-smoke-vm.sh" "$temp/release"
	grep -Fxq 'vm exec release-smoke -- printf release-smoke' "$FIXTURE_SMOKE_LOG"
	grep -Fxq 'vm stop release-smoke' "$FIXTURE_SMOKE_LOG"
	grep -Fxq 'vm rm release-smoke' "$FIXTURE_SMOKE_LOG"
	[[ $(tail -n 1 "$FIXTURE_SMOKE_LOG") == 'daemon exited' ]]
done
export FIXTURE_SMOKE_LOG=$temp/failed.log
if PATH="$temp/shim:$PATH" FIXTURE_EXEC_FAIL=1 bash "$repo/scripts/ci/release-smoke-vm.sh" \
	"$temp/release" >"$temp/rejected" 2>&1; then
	echo 'FAIL: smoke accepted failed exec' >&2
	exit 1
fi
grep -Fxq 'vm stop release-smoke --force' "$FIXTURE_SMOKE_LOG"
grep -Fxq 'vm rm release-smoke' "$FIXTURE_SMOKE_LOG"
[[ $(tail -n 1 "$FIXTURE_SMOKE_LOG") == 'daemon exited' ]]
echo 'release-smoke-vm-test: PASS'
