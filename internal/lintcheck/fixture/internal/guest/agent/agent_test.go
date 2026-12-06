package agent_test

import (
	"testing"

	cfg "github.com/albertsko/sbxr/internal/local/paths" // want: depguard:reusable depguard:guest
)

func TestX(t *testing.T) {
	t.Log(cfg.X)
}
