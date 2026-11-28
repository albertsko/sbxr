// Package daemon is a lint fixture.
package daemon

import (
	"errors"
	"net/http"
	sys "os"

	"charm.land/lipgloss/v2"                // want: depguard:charm
	"github.com/charmbracelet/colorprofile" // want: depguard:charm
	"sigs.k8s.io/yaml"                      // want: depguard:config
)

// X is a fixture symbol.
const X = lipgloss.X + colorprofile.X + yaml.X

// Stop covers renamed imports and function values.
func Stop() {
	exit := sys.Exit // want: forbidigo:os.Exit
	exit(1)
	sys.Exit(1) // want: forbidigo:os.Exit
}

// Recover covers banned recover and the allowed re-panic.
func Recover() {
	defer func() {
		if r := recover(); r != nil { // want: forbidigo:recover
			panic(r)
		}
	}()

	defer func() {
		r := recover() //nolint:forbidigo // Re-panics http.ErrAbortHandler; this is the allowed pattern.
		if err, ok := r.(error); ok && errors.Is(err, http.ErrAbortHandler) {
			panic(r)
		}
	}()
}
