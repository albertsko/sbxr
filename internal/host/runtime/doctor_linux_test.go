package runtime

import (
	"strings"
	"testing"
)

func TestResolvConf(t *testing.T) {
	t.Parallel()

	for _, conf := range []string{"nameserver 127.0.0.53", "search lan\nnameserver fe80::1%eth0"} {
		if err := checkResolvConf(strings.NewReader(conf)); err != nil {
			t.Errorf("%q: %v", conf, err)
		}
	}

	for _, conf := range []string{"# nameserver 1.1.1.1", "nameserver invalid\nnameserver ::1"} {
		if err := checkResolvConf(strings.NewReader(conf)); err == nil {
			t.Errorf("accepted %q", conf)
		}
	}
}
