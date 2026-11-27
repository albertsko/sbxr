// Command sbxr-vmm hosts one libkrun microVM.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/albertsko/sbxr/internal/protocol"
	"github.com/albertsko/sbxr/internal/protocol/workload"

	"github.com/albertsko/sbxr/internal/host/vm"
)

func main() {
	bootConfig := flag.String("boot-config", "", "physical-host VM device configuration")
	broker := flag.String("workloads", "", "private workload launch socket")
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

	if *supervised {
		go func() { var b [1]byte; _, _ = os.Stdin.Read(b[:]); os.Exit(1) }()
	}

	if *bootConfig != "" {
		if err := bootFromFile(*bootConfig); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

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

	shares := make([]vm.Share, len(params.Shares))
	for i, share := range params.Shares {
		shares[i] = vm.Share{Tag: fmt.Sprintf("sbxr%d", i), Path: share.Path, ReadOnly: share.ReadOnly}
	}

	spec := vm.Config{
		Library: *library, Kernel: *kernel, Initrd: *initrd, Console: *console,
		CommandLine: "console=hvc0 root=/dev/vda rootfstype=ext4 rootwait rw page_reporting.page_reporting_order=4",
		CPUs:        uint8(*cpus), MemoryMiB: uint32(*memory), //nolint:gosec // Resource bounds were checked above.
		Network: true, Shares: shares,
		Disks: []vm.Disk{{ID: "root", Path: *disk, ReadOnly: false}, {ID: "data", Path: *data, ReadOnly: false}},
		Sockets: []vm.Socket{
			{Port: 2375, Path: *socket, GuestListens: true},
			{Port: 2377, Path: *ports, GuestListens: true},
			{Port: 3128, Path: *egress, GuestListens: false},
		},
	}

	if *broker != "" {
		spec.Sockets = append(spec.Sockets, vm.Socket{Port: workload.EnginePort, Path: *broker, GuestListens: false})
	}

	if err := vm.Boot(spec); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}
}

func bootFromFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read boot configuration: %w", err)
	}

	var spec vm.Config
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("decode boot configuration: %w", err)
	}

	if err := vm.Boot(spec); err != nil {
		return fmt.Errorf("boot VM: %w", err)
	}

	return nil
}
