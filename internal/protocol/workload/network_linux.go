package workload

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/albertsko/sbxr/internal/protocol/stream"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// Interface describes one Docker-assigned Ethernet endpoint.
type Interface struct {
	Name      string
	MAC       net.HardwareAddr
	MTU       int
	Addresses []string
	Routes    []Route
}

// Route is an explicit Docker route. Connected routes follow from the assigned addresses.
type Route struct {
	Destination string
	Gateway     string
	Metric      int
}

// Network is the endpoint configuration Docker assigned before task start.
type Network struct {
	Time       int64
	Interfaces []Interface
}

// OpenTap creates a transient Ethernet TAP. Closing its descriptor removes the link.
func OpenTap(name string) (*os.File, netlink.Link, error) {
	req, err := unix.NewIfreq(name)
	if err != nil {
		return nil, nil, fmt.Errorf("name TAP: %w", err)
	}

	device, err := os.OpenFile("/dev/net/tun", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open TAP driver: %w", err)
	}

	req.SetUint16(unix.IFF_TAP | unix.IFF_NO_PI)

	if err := unix.IoctlIfreq(int(device.Fd()), unix.TUNSETIFF, req); err != nil {
		_ = device.Close()
		return nil, nil, fmt.Errorf("create TAP %s: %w", name, err)
	}

	link, err := netlink.LinkByName(name)
	if err != nil {
		_ = device.Close()
		return nil, nil, fmt.Errorf("look up TAP: %w", err)
	}

	return device, link, nil
}

// RelayPackets moves complete Ethernet frames between two kernels.
func RelayPackets(link *os.File, peer net.Conn) {
	defer func() { _ = link.Close(); _ = peer.Close() }()

	fd := int(link.Fd())
	if unix.SetNonblock(fd, false) != nil {
		return
	}

	go func() {
		var frame [65535]byte
		for {
			n, err := unix.Read(fd, frame[:])
			if errors.Is(err, unix.EINTR) {
				continue
			}

			if err != nil || stream.WriteDatagram(peer, frame[:n]) != nil {
				_ = peer.Close()
				return
			}
		}
	}()

	var frame [65535]byte
	for {
		packet, err := stream.ReadDatagram(peer, frame[:])
		if err != nil {
			return
		}

		if _, err := unix.Write(fd, packet); err != nil {
			return
		}
	}
}

// Ack reports whether a guest endpoint is ready.
func Ack(w io.Writer) error { return WriteString(w, "ready") }
