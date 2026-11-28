// Package cli is a lint fixture.
package cli

import (
	"os"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// Run may use charm modules, but not os.Exit.
func Run() {
	_ = lipgloss.X + colorprofile.X

	os.Exit(1) // want: forbidigo:os.Exit
}
