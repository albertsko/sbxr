package host_test

import (
	"testing"

	l "github.com/albertsko/sbxr/internal/local" // want: depguard:reusable
)

func TestX(t *testing.T) {
	t.Log(l.X)
}
