package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/protocol/stream"
	"github.com/albertsko/sbxr/internal/protocol/workload"
)

// serveNetwork runs in the engine-side network namespace Docker assigned to this task.
func serveNetwork() error {
	file := os.NewFile(3, "workload-network")

	conn, err := net.FileConn(file)
	_ = file.Close()

	if err != nil {
		return fmt.Errorf("open network channel: %w", err)
	}

	defer func() { _ = conn.Close() }()

	ready := os.NewFile(4, "network-ready")
	defer func() { _ = ready.Close() }()

	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("enumerate Docker links: %w", err)
	}

	plan := workload.Network{Time: time.Now().Unix(), Interfaces: nil}
	taps := make(map[string]*os.File)

	for _, link := range links {
		if link.Attrs().Flags&net.FlagLoopback != 0 {
			continue
		}

		endpoint, tap, err := attachEndpoint(link, len(taps))
		if err != nil {
			return err
		}

		taps[endpoint.Name] = tap
		plan.Interfaces = append(plan.Interfaces, endpoint)
	}

	b, err := json.Marshal(plan)
	if err != nil {
		return fmt.Errorf("encode Docker network: %w", err)
	}

	if err := workload.WriteString(conn, string(b)); err != nil {
		return fmt.Errorf("send network configuration: %w", err)
	}

	ack, err := workload.ReadString(conn)
	if err != nil || ack != "ready" {
		return fmt.Errorf("workload networking failed: %q (%w)", ack, err)
	}

	session, err := yamux.Server(conn, nil)
	if err != nil {
		return fmt.Errorf("open endpoint streams: %w", err)
	}

	defer func() { _ = session.Close() }()

	if _, err := ready.Write([]byte{1}); err != nil {
		return fmt.Errorf("report network ready: %w", err)
	}

	for {
		ch, err := session.Accept()
		if err != nil {
			return nil
		}

		kind, err := workload.ReadString(ch)
		if err != nil {
			_ = ch.Close()
			continue
		}

		if tap, ok := taps[kind]; ok {
			delete(taps, kind)

			go workload.RelayPackets(tap, ch)
		} else {
			go relayDNS(ch, kind)
		}
	}
}

func attachEndpoint(link netlink.Link, index int) (workload.Interface, *os.File, error) {
	a := link.Attrs()
	cfg := workload.Interface{Name: a.Name, MAC: a.HardwareAddr, MTU: a.MTU, Addresses: nil, Routes: nil}

	addrs, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return cfg, nil, fmt.Errorf("read %s addresses: %w", a.Name, err)
	}

	routes, err := netlink.RouteList(link, netlink.FAMILY_ALL)
	if err != nil {
		return cfg, nil, fmt.Errorf("read %s routes: %w", a.Name, err)
	}

	for _, r := range routes {
		if r.Gw == nil {
			continue
		}

		dest := ""
		if r.Dst != nil {
			dest = r.Dst.String()
		}

		cfg.Routes = append(cfg.Routes, workload.Route{Destination: dest, Gateway: r.Gw.String(), Metric: r.Priority})
	}

	for i := range addrs {
		cfg.Addresses = append(cfg.Addresses, addrs[i].IPNet.String())
		if err := netlink.AddrDel(link, &addrs[i]); err != nil {
			return cfg, nil, fmt.Errorf("transfer Docker address: %w", err)
		}
	}

	bridge := &netlink.Bridge{}

	bridge.Name = "sbxrbr" + strconv.Itoa(index)
	if err := netlink.LinkAdd(bridge); err != nil {
		return cfg, nil, fmt.Errorf("create endpoint bridge: %w", err)
	}

	tap, port, err := workload.OpenTap("sbxrtap" + strconv.Itoa(index))
	if err != nil {
		return cfg, nil, fmt.Errorf("open endpoint tap: %w", err)
	}
	// The workload TAP owns the original MAC. Keep it out of the bridge's local forwarding entries.
	mac := append(net.HardwareAddr(nil), a.HardwareAddr...)
	mac[0] = (mac[0] | 2) & 0xfe

	mac[5] ^= 0x80
	if err := netlink.LinkSetHardwareAddr(link, mac); err != nil {
		_ = tap.Close()
		return cfg, nil, fmt.Errorf("transfer endpoint MAC: %w", err)
	}

	for _, p := range []netlink.Link{link, port} {
		if err := netlink.LinkSetMaster(p, bridge); err != nil {
			_ = tap.Close()
			return cfg, nil, fmt.Errorf("connect bridge port: %w", err)
		}

		if err := netlink.LinkSetUp(p); err != nil {
			_ = tap.Close()
			return cfg, nil, fmt.Errorf("enable bridge port: %w", err)
		}
	}

	if err := netlink.LinkSetUp(bridge); err != nil {
		_ = tap.Close()
		return cfg, nil, fmt.Errorf("enable bridge: %w", err)
	}

	return cfg, tap, nil
}

func relayDNS(ch net.Conn, kind string) {
	defer func() { _ = ch.Close() }()

	network := "udp"
	if kind == "dns-tcp" {
		network = "tcp"
	} else if kind != "dns-udp" {
		return
	}

	c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(context.Background(), network, "127.0.0.11:53")
	if err != nil {
		return
	}

	defer func() { _ = c.Close() }()

	if network == "tcp" {
		workload.Relay(ch, c)
		return
	}

	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	var buf [65535]byte

	query, err := stream.ReadDatagram(ch, buf[:])
	if err != nil {
		return
	}

	if _, err := c.Write(query); err != nil {
		return
	}

	n, err := c.Read(buf[:])
	if err == nil {
		_ = stream.WriteDatagram(ch, buf[:n])
	}
}

func (m *dockerManager) connectNetwork(ctx context.Context) error {
	var ch net.Conn
	select {
	case ch = <-m.network:
	case <-ctx.Done():
		return fmt.Errorf("wait for workload network: %w", ctx.Err())
	case <-time.After(10 * time.Second):
		return fmt.Errorf("workload network channel missing")
	}

	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		_ = ch.Close()
		return fmt.Errorf("create endpoint pipe: %w", err)
	}

	child := os.NewFile(uintptr(pair[0]), "endpoint")
	local := os.NewFile(uintptr(pair[1]), "endpoint-relay")

	defer func() { _ = child.Close() }()

	conn, err := net.FileConn(local)

	_ = local.Close()
	if err != nil {
		_ = ch.Close()
		return fmt.Errorf("open endpoint pipe: %w", err)
	}

	go workload.Relay(ch, conn)

	read, write, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("create readiness pipe: %w", err)
	}

	defer func() { _ = read.Close(); _ = write.Close() }()

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate network helper: %w", err)
	}

	cmd := exec.CommandContext(m.life, "/usr/bin/nsenter", "--net=/proc/"+strconv.Itoa(m.anchor.Process.Pid)+"/ns/net", "--", self, "serve-network") //nolint:gosec // Use the supervised namespace anchor PID and installed shim executable.
	cmd.ExtraFiles = []*os.File{child, write}

	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start Docker endpoint: %w", err)
	}

	_ = child.Close()
	_ = write.Close()

	go func() { _ = cmd.Wait() }()

	_ = read.SetReadDeadline(time.Now().Add(15 * time.Second))

	var ack [1]byte
	if _, err := io.ReadFull(read, ack[:]); err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("configure Docker endpoint: %w", err)
	}

	return nil
}
