package agent_test

import (
	"testing"

	"github.com/albertsko/sbxr/internal/guest/dockerproxy" // want: depguard:reusable
	cfg "github.com/albertsko/sbxr/internal/local/config"  // want: depguard:reusable depguard:guest
)

func TestX(t *testing.T) {
	t.Log(dockerproxy.X, cfg.X)
}
