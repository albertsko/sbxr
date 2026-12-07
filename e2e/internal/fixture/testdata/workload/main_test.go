package main

import (
	"strings"
	"testing"
)

func TestDefaultRouteRows(t *testing.T) {
	t.Parallel()
	ipv4 := "eth0\t00000000\t0100C80A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	ipv6 := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fd005b58000000000000000000000001 00000000 00000000 00000000 00000003 eth0\n"
	for _, tc := range []struct {
		name, table string
		v6, want    bool
	}{
		{"v4", ipv4, false, true}, {"v6", ipv6, true, true},
		{"v4 wrong mask", strings.Replace(ipv4, "\t00000000\t0\t0\t0", "\t00FFFFFF\t0\t0\t0", 1), false, false},
		{"v4 wrong interface", strings.Replace(ipv4, "eth0", "eth1", 1), false, false},
		{"v4 wrong destination", strings.Replace(ipv4, "\t00000000\t0100C80A", "\t0001C80A\t0100C80A", 1), false, false},
		{"v6 specific route", strings.Replace(ipv6, " 00 ", " 40 ", 1), true, false},
		{"v6 wrong destination", strings.Replace(ipv6, "00000000000000000000000000000000", "fd005b58000000000000000000000000", 1), true, false},
		{"v6 wrong interface", strings.Replace(ipv6, "eth0", "eth1", 1), true, false},
		{"v6 unrelated gateway", strings.Replace(ipv6, "fd005b58000000000000000000000001", "00000000000000000000000000000000", 1) + strings.Replace(ipv6, " 00 ", " 40 ", 1), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := hasDefaultRoute(tc.table, tc.v6); got != tc.want {
				t.Fatalf("default route=%t, want %t", got, tc.want)
			}
		})
	}
}
