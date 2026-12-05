package suite

import "fmt"

// ValidateRunners checks the full registry against the runner names before filtering.
func ValidateRunners[T any](registry []Step, runners map[string]T) error {
	names := make(map[string]bool, len(registry))
	for _, step := range registry {
		if _, ok := runners[step.Name]; !ok {
			return fmt.Errorf("step %q has no runner", step.Name)
		}

		names[step.Name] = true
	}

	for name := range runners {
		if !names[name] {
			return fmt.Errorf("runner %q has no registry entry", name)
		}
	}

	return nil
}
