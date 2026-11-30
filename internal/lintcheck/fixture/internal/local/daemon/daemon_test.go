package daemon_test

import (
	"testing"

	"github.com/stretchr/testify/mock" // want: depguard:mocks
	"go.uber.org/mock/gomock"          // want: depguard:mocks
)

func TestX(t *testing.T) {
	t.Log(mock.X, gomock.X)
}
