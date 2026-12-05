// Package quickstart executes the classified quickstart documentation.
package quickstart

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Step is one classified shell fence.
type Step struct{ Name, Mode, Body string }

const (
	stepInit        = "init"
	stepCreate      = "create"
	stepEnvironment = "environment"
	stepContext     = "context"
	stepDeny        = "deny"
	stepPreview     = "preview"
	stepAllow       = "allow"
	stepCredential  = "credential"
	foreground      = "foreground"
)

// Parse selects the documented quickstart steps.
func Parse(markdown []byte) ([]Step, error) {
	required := []struct{ Name, Mode string }{
		{Name: stepInit, Mode: foreground},
		{Name: "doctor", Mode: foreground},
		{Name: stepCreate, Mode: foreground},
		{Name: stepContext, Mode: foreground},
		{Name: stepEnvironment, Mode: foreground},
		{Name: "inspect", Mode: foreground},
		{Name: "nginx", Mode: "background"},
		{Name: "loopback", Mode: "second-terminal"},
		{Name: stepDeny, Mode: "expected-denial"},
		{Name: "denied", Mode: foreground},
		{Name: stepPreview, Mode: foreground},
		{Name: stepAllow, Mode: foreground},
		{Name: "retry", Mode: foreground},
		{Name: stepCredential, Mode: foreground},
		{Name: "remove-interactive", Mode: "alternative"},
		{Name: "remove", Mode: foreground},
	}
	marker := regexp.MustCompile(`^<!-- quickstart: ([\w-]+) ([\w-]+) -->$`)

	var (
		steps   []Step
		pending []string
	)

	lines := strings.SplitAfter(normalizeNewlines(string(markdown)), "\n")
	for i := 0; i < len(lines); i++ {
		text := strings.TrimSpace(lines[i])
		switch {
		case strings.HasPrefix(text, "<!-- quickstart:"):
			match := marker.FindStringSubmatch(text)
			if match == nil || pending != nil {
				return nil, errors.New("invalid or duplicate fence metadata")
			}

			pending = match
		case strings.HasPrefix(text, "```") || strings.HasPrefix(text, "~~~"):
			var body strings.Builder

			i++
			for ; i < len(lines) && strings.TrimSpace(lines[i]) != text[:3]; i++ {
				body.WriteString(lines[i])
			}

			if i == len(lines) {
				return nil, errors.New("unterminated fence")
			}

			if text == "```text" && pending == nil {
				continue
			}

			if text != "```sh" || pending == nil || strings.TrimSpace(body.String()) == "" {
				return nil, errors.New("unclassified or empty fence")
			}

			if len(steps) >= len(required) ||
				pending[1] != required[len(steps)].Name || pending[2] != required[len(steps)].Mode {
				return nil, fmt.Errorf("unexpected classification: %v", pending[1:])
			}

			steps = append(steps, Step{Name: pending[1], Mode: pending[2], Body: body.String()})
			pending = nil
		case pending != nil && text != "":
			return nil, errors.New("metadata must immediately precede a fence")
		}
	}

	if pending != nil || len(steps) != len(required) {
		return nil, errors.New("required steps missing or out of order")
	}

	return steps, nil
}
