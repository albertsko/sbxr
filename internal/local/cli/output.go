package cli

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"strings"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/term"

	"github.com/albertsko/sbxr/internal/proto/api"
)

// Renderer writes either stable JSON or human-readable command data.
type Renderer struct {
	output      io.Writer
	json        bool
	style       bool
	headerStyle lipgloss.Style
}

type errorOutput struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    api.ErrorCode `json:"code"`
	Message string        `json:"message"`
}

// NewRenderer returns a renderer for output.
func NewRenderer(output io.Writer, jsonOutput bool, environ []string) Renderer {
	style := styleAllowed(output, environ)
	headerStyle := lipgloss.NewStyle()

	if style {
		profile := colorprofile.Detect(output, environ)
		accent := profile.Convert(lipgloss.Color("#7D56F4"))
		headerStyle = headerStyle.Bold(true).Foreground(accent)
	}

	return Renderer{
		output:      output,
		json:        jsonOutput,
		style:       style,
		headerStyle: headerStyle,
	}
}

// WriteError writes one human or JSON error diagnostic.
func WriteError(output io.Writer, jsonOutput bool, environ []string, err error) {
	if jsonOutput {
		renderer := NewRenderer(output, true, environ)
		_ = renderer.Data(errorOutput{
			Error: errorDetail{
				Code:    Code(err),
				Message: err.Error(),
			},
		})

		return
	}

	prefix := "sbxr:"

	if styleAllowed(output, environ) {
		profile := colorprofile.Detect(output, environ)
		failure := profile.Convert(lipgloss.Color("#FF5F5F"))
		prefix = lipgloss.NewStyle().Bold(true).Foreground(failure).Render(prefix)
	}

	_, _ = fmt.Fprintf(output, "%s %s\n", prefix, err)
}

// JSON reports whether this renderer writes JSON.
func (r Renderer) JSON() bool {
	return r.json
}

// Data writes value as one JSON object.
func (r Renderer) Data(value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode command output: %w", err)
	}

	payload = append(payload, '\n')
	if _, err := r.output.Write(payload); err != nil {
		return fmt.Errorf("write command output: %w", err)
	}

	return nil
}

// Line writes one human-readable data line.
func (r Renderer) Line(value string) error {
	if _, err := fmt.Fprintln(r.output, value); err != nil {
		return fmt.Errorf("write command output: %w", err)
	}

	return nil
}

// Table writes a human-readable table.
func (r Renderer) Table(headers []string, rows [][]string) error {
	display := table.New().
		Headers(headers...).
		Rows(rows...).
		Border(lipgloss.ASCIIBorder()).
		BorderRow(false).
		BorderColumn(false).
		StyleFunc(func(row, _ int) lipgloss.Style {
			if row == table.HeaderRow && r.style {
				return r.headerStyle
			}

			return lipgloss.NewStyle()
		})

	if _, err := fmt.Fprintln(r.output, display.Render()); err != nil {
		return fmt.Errorf("write command output: %w", err)
	}

	return nil
}

// IsTerminal reports whether stream is a terminal.
func IsTerminal(stream any) bool {
	file, ok := stream.(interface{ Fd() uintptr })
	return ok && term.IsTerminal(file.Fd())
}

func styleAllowed(output io.Writer, environ []string) bool {
	if !IsTerminal(output) {
		return false
	}

	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		switch {
		case name == "NO_COLOR":
			return false
		case name == "TERM" && value == "dumb":
			return false
		}
	}

	return colorprofile.Detect(output, environ) != colorprofile.NoTTY
}

// Environment returns a copy of the process environment for a renderer.
func Environment() []string {
	return os.Environ()
}
