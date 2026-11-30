package proto_test

import (
	"testing"

	"github.com/golang/mock/gomock" // want: depguard:proto depguard:mocks
)

func TestX(t *testing.T) {
	t.Log(gomock.X)
}
