package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/miekg/dns"
	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "read" {
		data, err := os.ReadFile(os.Args[2])
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		_, _ = os.Stdout.Write(data)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "https" {
		if err := probeHTTPS(); err != nil {
			fmt.Println("HTTPS ERROR", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "egress-echo" {
		if err := egressEcho(); err != nil {
			fmt.Println("ECHO DENIED", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "dns" {
		if err := queryDNS(); err != nil {
			fmt.Println("DNS ERROR", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "dns-dial" {
		if len(os.Args) != 3 {
			fmt.Println("dns-dial requires one address")
			os.Exit(1)
		}
		conn, err := net.DialTimeout("tcp", os.Args[2], 3*time.Second)
		if err != nil {
			fmt.Println("DIAL DENIED", err)
			os.Exit(1)
		}
		conn.Close()
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "nested-cgroup" {
		data, err := os.ReadFile("/proc/self/cgroup")
		if err != nil {
			panic(err)
		}
		group := strings.TrimSpace(strings.TrimPrefix(string(data), "0::"))
		if err := os.MkdirAll("/sys/fs/cgroup"+group+"/left/child", 0700); err != nil {
			panic(err)
		}
		fmt.Println("NESTED CGROUP")
		return
	}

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

	if len(os.Args) > 1 && (os.Args[1] == "stubborn-child" || os.Args[1] == "stubborn-leaf") {
		signal.Ignore(syscall.SIGHUP, syscall.SIGTERM)
		kind := strings.TrimPrefix(os.Args[1], "stubborn-")
		if kind == "child" {
			child := exec.Command("/workload", "stubborn-leaf")
			child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			child.Stdout = os.Stdout
			child.Stderr = os.Stderr
			if err := child.Start(); err != nil {
				panic(err)
			}
			for {
				if _, err := os.Stat("/tmp/exec-leaf.record"); err == nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
		}
		saveExecMember(kind)
		if kind == "child" {
			fmt.Println("CHILD READY")
		}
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
	if len(os.Args) > 1 && (os.Args[1] == "check-child" || os.Args[1] == "check-live-child") {
		alive := os.Args[1] == "check-live-child"
		for _, kind := range []string{"child", "leaf"} {
			if err := checkExecMember(kind, alive); err != nil {
				fmt.Println(err)
				os.Exit(1)
			}
		}
		if alive {
			fmt.Println("EXEC MEMBERS VERIFIED")
		} else {
			fmt.Println("CHILD GONE")
		}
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
	if len(os.Args) > 1 && os.Args[1] == "lifecycle" {
		proof, err := os.OpenFile("/lifecycle-proof", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		if _, err := proof.WriteString("synced-before-crash"); err != nil {
			panic(err)
		}
		if err := proof.Sync(); err != nil {
			panic(err)
		}
		if err := proof.Close(); err != nil {
			panic(err)
		}
		if err := os.WriteFile("/lifecycle-activity", []byte("busy"), 0o600); err != nil {
			panic(err)
		}
		syscall.Sync()
		if err := os.WriteFile("/tmp/lifecycle-ready", []byte("ready"), 0o600); err != nil {
			panic(err)
		}

		go func() {
			for {
				if err := os.WriteFile("/lifecycle-activity", []byte("busy"), 0o600); err != nil {
					panic(err)
				}
				syscall.Sync()
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	fmt.Println("READY")
	<-signals
	if len(os.Args) > 1 && os.Args[1] == "lifecycle" {
		fmt.Println("STOP RECEIVED")
		record := fmt.Sprintf("%s %d", hostname, time.Now().UnixNano())
		if err := os.WriteFile("/lifecycle-stop", []byte(record), 0o600); err != nil {
			panic(err)
		}
		syscall.Sync()
		time.Sleep(2 * time.Second)
	}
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
	if err := checkImageXattr("/metadata/owned", "user.bytes", "610062"); err != nil {
		return err
	}
	return checkImageXattr("/metadata/owned", "security.capability", "0100000200040000000000000000000000000000")
}

func checkImageXattr(path, name, want string) error {
	data := make([]byte, 64)
	n, err := unix.Getxattr(path, name, data)
	if err != nil {
		return fmt.Errorf("read xattr %s: %w", name, err)
	}
	if fmt.Sprintf("%x", data[:n]) != want {
		return fmt.Errorf("xattr %s: want %s, got %x", name, want, data[:n])
	}
	return nil
}

func saveExecMember(kind string) {
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		panic(err)
	}
	group, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		panic(err)
	}
	record := fmt.Sprintf("%d\n%s\n%s", os.Getpid(), strings.Fields(string(stat))[21], strings.TrimSpace(strings.TrimPrefix(string(group), "0::")))
	if err := os.WriteFile("/tmp/exec-"+kind+".record", []byte(record), 0o600); err != nil {
		panic(err)
	}
}

func checkExecMember(kind string, alive bool) error {
	data, err := os.ReadFile("/tmp/exec-" + kind + ".record")
	if err != nil {
		return err
	}
	record := strings.Split(string(data), "\n")
	if len(record) != 3 || !strings.Contains(record[2], "/exec-") {
		return fmt.Errorf("invalid exec identity: %q", data)
	}
	stat, statErr := os.ReadFile("/proc/" + record[0] + "/stat")
	same := statErr == nil && strings.Fields(string(stat))[21] == record[1]
	command, _ := os.ReadFile("/proc/" + record[0] + "/cmdline")
	if same != alive {
		return fmt.Errorf("exec %s identity alive=%v want=%v: %s %q", kind, same, alive, stat, command)
	}
	if alive && !strings.Contains(string(command), "stubborn-"+kind) {
		return fmt.Errorf("wrong exec process: %q", command)
	}
	members, err := os.ReadFile("/sys/fs/cgroup" + record[2] + "/cgroup.procs")
	if !alive && os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if alive && !strings.Contains("\n"+string(members), "\n"+record[0]+"\n") {
		return fmt.Errorf("exec %s absent from cgroup %s: %s", kind, record[2], members)
	}
	if !alive && len(members) != 0 {
		return fmt.Errorf("exec cgroup %s still populated: %s", record[2], members)
	}
	return nil
}

func queryDNS() error {
	if len(os.Args) != 6 {
		return fmt.Errorf("dns requires transport, destination, name and type")
	}
	q := new(dns.Msg).SetQuestion(dns.Fqdn(os.Args[4]), dns.StringToType[os.Args[5]])
	client := &dns.Client{Net: os.Args[2], Timeout: 5 * time.Second}
	answer, _, err := client.ExchangeContext(context.Background(), q, os.Args[3])
	if err != nil {
		return err
	}
	wire, err := answer.Pack()
	if err != nil {
		return err
	}
	fmt.Printf("%x\n", wire)
	return nil
}

func egressEcho() error {
	if len(os.Args) != 5 {
		return fmt.Errorf("echo requires transport, destination and nonce")
	}
	conn, err := net.DialTimeout(os.Args[2], os.Args[3], 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	if _, err := conn.Write([]byte(os.Args[4])); err != nil {
		return err
	}
	reply := make([]byte, len(os.Args[4]))
	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}
	if string(reply) != os.Args[4] {
		return fmt.Errorf("unexpected echo %q", reply)
	}
	fmt.Println(string(reply))
	return nil
}
