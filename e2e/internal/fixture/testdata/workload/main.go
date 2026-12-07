package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	hostname, _ := os.Hostname()
	cgroups, _ := os.ReadFile("/proc/self/cgroup")
	fmt.Printf("IDENTITY uid=%d gid=%d hostname=%s cgroup=%s\n", os.Getuid(), os.Getgid(), hostname, cgroups)
	if len(os.Args) > 1 && os.Args[1] == "cgroups" {
		child := "/sys/fs/cgroup/task7"
		if err := os.Mkdir(child, 0o755); err != nil {
			fmt.Println("CGROUP ERROR", err)
			os.Exit(1)
		}
		if err := os.WriteFile(child+"/cgroup.procs", []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
			fmt.Println("CGROUP ERROR", err)
			os.Exit(1)
		}
		if err := os.WriteFile("/sys/fs/cgroup/cgroup.subtree_control", []byte("+memory"), 0o600); err != nil {
			fmt.Println("CGROUP ERROR", err)
			os.Exit(1)
		}
		fmt.Println("CGROUP OK")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "exit42" {
		os.Exit(42)
	}
	if len(os.Args) > 1 && os.Args[1] == "network" {
		if err := network(); err != nil {
			fmt.Println("NETWORK ERROR:", err)
			os.Exit(1)
		}
		fmt.Println("NETWORK OK")
		return
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	fmt.Println("READY")
	<-signals
	fmt.Println("STOP SIGNAL")
}

func network() error {
	device, err := net.InterfaceByName("eth0")
	if err != nil {
		return err
	}
	addresses, err := device.Addrs()
	if err != nil {
		return err
	}
	text := fmt.Sprint(addresses)
	if !strings.Contains(text, "10.200.0.2/24") || !strings.Contains(text, "fd00:5b58::2/64") {
		return fmt.Errorf("addresses: %s", text)
	}
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil || !hasDefaultRoute(string(routes), false) {
		return fmt.Errorf("IPv4 route: %s %v", routes, err)
	}
	routes, err = os.ReadFile("/proc/net/ipv6_route")
	if err != nil || !hasDefaultRoute(string(routes), true) {
		return fmt.Errorf("IPv6 route: %s %v", routes, err)
	}
	dns, err := os.ReadFile("/etc/resolv.conf")
	if err != nil || strings.TrimSpace(string(dns)) != "nameserver 10.200.0.1" {
		return fmt.Errorf("resolver: %s %v", dns, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resolver := &net.Resolver{PreferGo: true}
	if _, err := resolver.LookupHost(ctx, "example.com"); err != nil {
		return fmt.Errorf("gateway DNS: %w", err)
	}
	for index, protocol := range []string{"tcp", "udp"} {
		conn, err := (&net.Dialer{}).DialContext(ctx, protocol, os.Args[index+2])
		if err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte("ping")); err != nil {
			conn.Close()
			return err
		}
		response := make([]byte, 4)
		_, err = io.ReadFull(conn, response)
		conn.Close()
		if err != nil || string(response) != "pong" {
			return fmt.Errorf("%s echo: %q %v", protocol, response, err)
		}
	}
	return nil
}

func hasDefaultRoute(routes string, ipv6 bool) bool {
	for line := range strings.SplitSeq(routes, "\n") {
		fields := strings.Fields(line)
		if !ipv6 && len(fields) >= 8 && fields[0] == "eth0" && fields[1] == "00000000" &&
			fields[2] == "0100C80A" && fields[7] == "00000000" {
			return true
		}
		if ipv6 && len(fields) == 10 && fields[0] == "00000000000000000000000000000000" &&
			fields[1] == "00" && fields[4] == "fd005b58000000000000000000000001" && fields[9] == "eth0" {
			return true
		}
	}
	return false
}
