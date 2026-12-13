//go:build ignore

// Inspect stdin as data. Never load a target binary or invoke its interpreter.
package main

import (
	"debug/elf"
	"encoding/json"
	"io"
	"log"
	"os"
	"strings"
)

func main() {
	f, err := elf.NewFile(os.Stdin)
	if err != nil {
		log.Fatal(err)
	}

	var interpreter string
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(p.Open(), 4096))
		if err != nil || len(data) == 0 || data[len(data)-1] != 0 {
			log.Fatal("invalid PT_INTERP")
		}
		interpreter = strings.TrimSuffix(string(data), "\x00")
	}

	libs, err := f.ImportedLibraries()
	if err != nil {
		log.Fatal(err)
	}
	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		paths, err := f.DynString(tag)
		if err != nil || len(paths) != 0 {
			log.Fatal("unexpected library search path")
		}
	}

	if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"interpreter": interpreter, "needed": libs}); err != nil {
		log.Fatal(err)
	}
}
