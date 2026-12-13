// Command sbxr manages persistent local microVMs.
package main

import (
	"context"
	"os"
	"runtime/debug"

	"github.com/albertsko/sbxr/internal/host/cli"
	"github.com/albertsko/sbxr/internal/host/daemon"
	"github.com/albertsko/sbxr/internal/host/runtime"
)

// The packaging tasks set version through -ldflags.
var version = "dev"

func main() {
	info, _ := debug.ReadBuildInfo()
	daemon.Version = resolveVersion(version, info)
	os.Exit(cli.Run(context.Background(), daemon.Version, runtime.Run, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func resolveVersion(linked string, info *debug.BuildInfo) string {
	if linked == "dev" && info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}

	return linked
}
