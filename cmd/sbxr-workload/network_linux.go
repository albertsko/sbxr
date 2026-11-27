package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/mdlayher/vsock"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/protocol/stream"
	"github.com/albertsko/sbxr/internal/protocol/workload"
)

func workloadNetwork(ctx context.Context) error {
	conn, err := vsock.DialContext(ctx, vsock.Host, workload.NetworkPort, nil)
	if err != nil {
		return fmt.Errorf("dial Docker network: %w", err)
	}
	defer func() { _ = conn.Close() }()

	data, err := workload.ReadString(conn)
	if err != nil {
		return fmt.Errorf("read Docker endpoint configuration: %w", err)
	}

	var plan workload.Network
	if err := json.Unmarshal([]byte(data), &plan); err != nil {
		return fmt.Errorf("decode network: %w", err)
	}

	if err := unix.Settimeofday(&unix.Timeval{Sec: plan.Time, Usec: 0}); err != nil {
		return fmt.Errorf("set guest clock: %w", err)
	}

	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("find loopback: %w", err)
	}

	if err := netlink.LinkSetUp(lo); err != nil {
		return fmt.Errorf("enable loopback: %w", err)
	}

	taps := make(map[string]*os.File)

	for _, nic := range plan.Interfaces {
		f, err := configureTap(nic)
		if err != nil {
			return err
		}

		taps[nic.Name] = f
	}

	if err := workload.Ack(conn); err != nil {
		return fmt.Errorf("acknowledge network configuration: %w", err)
	}

	session, err := yamux.Client(conn, nil)
	if err != nil {
		return fmt.Errorf("open Docker endpoint streams: %w", err)
	}

	defer func() { _ = session.Close() }()

	for name, f := range taps {
		ch, err := session.Open()
		if err != nil {
			return fmt.Errorf("open Ethernet stream: %w", err)
		}

		if err := workload.WriteString(ch, name); err != nil {
			_ = ch.Close()
			return fmt.Errorf("select Ethernet stream: %w", err)
		}
		go workload.RelayPackets(f, ch)
	}

	go serveDNS(ctx, session)

	<-session.CloseChan()

	return nil
}

func configureTap(nic workload.Interface) (*os.File, error) {
	f, link, err := workload.OpenTap(nic.Name)
	if err != nil {
		return nil, fmt.Errorf("open workload tap: %w", err)
	}

	if err := netlink.LinkSetHardwareAddr(link, nic.MAC); err != nil {
		return nil, fmt.Errorf("set workload address: %w", err)
	}

	if err := netlink.LinkSetMTU(link, nic.MTU); err != nil {
		return nil, fmt.Errorf("set workload MTU: %w", err)
	}

	if err := netlink.LinkSetUp(link); err != nil {
		return nil, fmt.Errorf("enable workload link: %w", err)
	}

	for _, s := range nic.Addresses {
		a, err := netlink.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("decode workload address: %w", err)
		}

		if err := netlink.AddrReplace(link, a); err != nil {
			return nil, fmt.Errorf("add workload address: %w", err)
		}
	}

	for _, r := range nic.Routes {
		route := netlink.Route{LinkIndex: link.Attrs().Index, Gw: net.ParseIP(r.Gateway), Priority: r.Metric}
		if r.Destination != "" {
			_, route.Dst, err = net.ParseCIDR(r.Destination)
			if err != nil {
				return nil, fmt.Errorf("decode workload route: %w", err)
			}
		}

		if err := netlink.RouteReplace(&route); err != nil {
			return nil, fmt.Errorf("install workload route: %w", err)
		}
	}

	return f, nil
}

func serveDNS(ctx context.Context, s *yamux.Session) {
	lc := net.ListenConfig{}

	const addr = "127.0.0.11:53"

	udp, err := lc.ListenPacket(ctx, "udp4", addr)
	if err != nil {
		return
	}

	defer func() { _ = udp.Close() }()

	tcp, err := lc.Listen(ctx, "tcp4", addr)
	if err != nil {
		return
	}

	defer func() { _ = tcp.Close() }()

	go func() { <-s.CloseChan(); _ = udp.Close(); _ = tcp.Close() }()
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}

			go func() {
				ch, err := s.Open()
				if err != nil {
					_ = c.Close()
					return
				}

				if workload.WriteString(ch, "dns-tcp") != nil {
					_ = c.Close()
					_ = ch.Close()

					return
				}

				workload.Relay(c, ch)
			}()
		}
	}()

	for {
		buf := make([]byte, 65535)

		n, addr, err := udp.ReadFrom(buf)
		if err != nil {
			return
		}

		go func() {
			ch, err := s.Open()
			if err != nil {
				return
			}
			defer func() { _ = ch.Close() }()

			_ = ch.SetDeadline(time.Now().Add(8 * time.Second))
			if workload.WriteString(ch, "dns-udp") != nil || stream.WriteDatagram(ch, buf[:n]) != nil {
				return
			}

			response, err := stream.ReadDatagram(ch, buf)
			if err == nil {
				_, _ = udp.WriteTo(response, addr)
			}
		}()
	}
}
