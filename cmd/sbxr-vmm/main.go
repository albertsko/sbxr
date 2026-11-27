// Command sbxr-vmm hosts one libkrun microVM.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/albertsko/sbxr/internal/protocol"

	"github.com/albertsko/sbxr/internal/host/vm"
)

func main() {
	config := flag.String("config", "", "private host configuration")
	library := flag.String("library", "", "absolute libkrun path")
	kernel := flag.String("kernel", "", "uncompressed Ubuntu kernel")
	initrd := flag.String("initrd", "", "Ubuntu initramfs")
	data := flag.String("data", "", "writable Docker data disk")
	disk := flag.String("disk", "", "writable raw Ubuntu disk")
	console := flag.String("console", "", "console log file")
	ports := flag.String("ports", "", "private published port socket")
	supervised := flag.Bool("supervised", false, "exit if the parent daemon disconnects")
	egress := flag.String("egress", "", "private egress socket path")
	socket := flag.String("socket", "", "private Docker API socket path")
	cpus := flag.Uint("cpus", 2, "virtual CPUs")
	memory := flag.Uint("memory", 1024, "guest memory in MiB")

	flag.Parse()

	if *library == "" || *kernel == "" || *initrd == "" || *disk == "" || *data == "" || *ports == "" || *console == "" || *socket == "" || *egress == "" || *cpus < 1 || *cpus > 255 || *memory < 1 || *memory > 1<<22 || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}

	var params protocol.Params

	dataBytes, err := os.ReadFile(*config)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err := json.Unmarshal(dataBytes, &params); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if *supervised {
		go func() { var b [1]byte; _, _ = os.Stdin.Read(b[:]); os.Exit(1) }()
	}

	if err := vm.Boot(*library, *kernel, *initrd, *disk, *data, *console, *socket, *egress, *ports, uint8(*cpus), uint32(*memory), params.Shares); err != nil { //nolint:gosec // Resource bounds were checked above.
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}
}
