// Command sbxr is a lint fixture.
package main

import (
	"fmt"
	xos "os"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

func main() {
	defer func() {
		_ = recover() // want: forbidigo:recover
	}()

	fmt.Println(lipgloss.X, colorprofile.X)
	xos.Exit(0)
}
