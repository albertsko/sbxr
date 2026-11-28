// Command schema generates sbxr's versioned JSON Schemas.
package main

import (
	"os"

	"github.com/albertsko/sbxr/internal/local/config"
)

func main() {
	if len(os.Args) != 2 {
		panic("usage: schema <output-directory>")
	}

	if err := config.GenerateSchemas(os.Args[1]); err != nil {
		panic(err)
	}
}
