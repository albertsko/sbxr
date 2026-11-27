package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
)

func configureNetwork(ctx context.Context) error {
	interfaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("find guest NIC: %w", err)
	}

	for _, nic := range interfaces {
		if nic.HardwareAddr.String() != "02:00:00:00:00:02" {
			continue
		}

		const (
			device  = "dev"
			replace = "replace"
		)
		for _, args := range [][]string{
			{"link", "set", device, nic.Name, "up"},
			{"addr", replace, "192.168.127.2/24", device, nic.Name},
			{"route", replace, "default", "via", "192.168.127.1", device, nic.Name},
			{"-6", "addr", replace, "fd12:7362:7872::2/64", device, nic.Name, "nodad"},
			{"-6", "route", replace, "default", "via", "fd12:7362:7872::1", device, nic.Name},
		} {
			if data, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput(); err != nil {
				return fmt.Errorf("configure guest network: %s: %w", data, err)
			}
		}

		return nil
	}

	return errors.New("waiting for sbxr virtio-net interface")
}
