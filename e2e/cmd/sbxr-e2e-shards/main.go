// Command sbxr-e2e-shards validates local shard selection and emits the CI matrix.
package main

import (
	"encoding/json/v2"
	"fmt"
	"os"

	"github.com/albertsko/sbxr/e2e/internal/suite"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "matrix" {
		if err := json.MarshalWrite(os.Stdout, append(suite.Shards(), suite.Helpers)); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)

			os.Exit(1)
		}

		return
	}

	group, err := suite.PackageGroup(os.Getenv("SBXR_E2E_SHARD"))
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}

	_, _ = fmt.Fprintln(os.Stdout, group)
}
