package main

import (
	"context"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "process" {
		cwd, _ := os.Getwd()
		fmt.Printf("%s|%d|%d|%s", os.Getenv("TASK8_ENV"), os.Getuid(), os.Getgid(), cwd)
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "metadata" {
		if err := metadata(); err != nil {
			fmt.Println("METADATA ERROR", err)
			os.Exit(1)
		}
		fmt.Println("METADATA OK")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "echo" {
		fmt.Printf("ARGS %q\n", os.Args[2:])
		_, _ = io.Copy(os.Stdout, os.Stdin)
		fmt.Fprint(os.Stderr, "done")
		os.Exit(7)
	}
	if len(os.Args) > 1 && os.Args[1] == "signal" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {}
	}

	if len(os.Args) > 1 && (os.Args[1] == "tty" || os.Args[1] == "tty-only") {
		var size [4]uint16
		_, _, err := syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
		if err != 0 {
			fmt.Println("TTY ERROR", err)
			os.Exit(1)
		}
		fmt.Printf("SIZE %d %d\n", size[0], size[1])
		if os.Args[1] == "tty-only" {
			return
		}
		for i := 0; i < 500; i++ {
			time.Sleep(10 * time.Millisecond)
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
			if size[0] == 40 && size[1] == 100 {
				fmt.Println("RESIZED")
				return
			}
		}
		os.Exit(1)
	}

	if len(os.Args) > 1 && os.Args[1] == "stubborn-child" {
		signal.Ignore(syscall.SIGHUP, syscall.SIGTERM)
		_ = os.WriteFile("/tmp/exec-child.pid", []byte(strconv.Itoa(os.Getpid())), 0600)
		fmt.Println("CHILD READY")
		for {
			time.Sleep(time.Second)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "stubborn" {
		child := exec.Command("/workload", "stubborn-child")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			panic(err)
		}
		_ = child.Wait()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "check-child" {
		data, err := os.ReadFile("/tmp/exec-child.pid")
		if err != nil {
			panic(err)
		}
		pid, _ := strconv.Atoi(string(data))
		if syscall.Kill(pid, 0) == nil {
			stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
			fmt.Println("CHILD ALIVE", string(stat))
			os.Exit(1)
		}
		fmt.Println("CHILD GONE")
		return
	}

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
	go func() {
		children := make(chan os.Signal, 1)
		signal.Notify(children, syscall.SIGCHLD)
		for range children {
			for {
				pid, _ := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
				if pid <= 0 {
					break
				}
			}
		}
	}()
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

func metadata() error {
	var owned, hard, device syscall.Stat_t
	if err := syscall.Stat("/metadata/owned", &owned); err != nil {
		return err
	}
	if owned.Uid != 123 || owned.Gid != 456 || owned.Mode&07777 != 04751 {
		return fmt.Errorf("ownership/mode: %+v", owned)
	}
	if err := syscall.Stat("/metadata/hard", &hard); err != nil || hard.Ino != owned.Ino {
		return fmt.Errorf("hardlink: %v", err)
	}
	if err := syscall.Stat("/metadata/device", &device); err != nil || device.Mode&syscall.S_IFMT != syscall.S_IFCHR || device.Rdev != 259 {
		return fmt.Errorf("device: %v %+v", err, device)
	}
	if err := syscall.Stat("/metadata/block", &device); err != nil || device.Mode&syscall.S_IFMT != syscall.S_IFBLK || device.Rdev != 1801 {
		return fmt.Errorf("block device: %v %+v", err, device)
	}
	for name, want := range map[string]string{"Case": "UPR", "case": "low", "opaque/upper": "abc"} {
		data, err := os.ReadFile("/metadata/" + name)
		if err != nil || string(data) != want {
			return fmt.Errorf("file %s: %q %v", name, data, err)
		}
	}
	for _, name := range []string{"gone", "opaque/lower", "opaque/.wh..wh..opq"} {
		if _, err := os.Stat("/metadata/" + name); !os.IsNotExist(err) {
			return fmt.Errorf("whiteout %s: %v", name, err)
		}
	}
	if err := checkImageXattr("/metadata/owned", "user.bytes", "610062"); err != nil { return err }
 return checkImageXattr("/metadata/owned", "security.capability", "0100000200040000000000000000000000000000")
}

func checkImageXattr(path, name, want string) error {
 data := make([]byte, 64)
 n, err := unix.Getxattr(path, name, data)
 if err != nil { return fmt.Errorf("read xattr %s: %w", name, err) }
 if fmt.Sprintf("%x", data[:n]) != want {
  return fmt.Errorf("xattr %s: %x %v", name, data[:n], err)
 }
 return nil
}
