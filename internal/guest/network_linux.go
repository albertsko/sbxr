package guest

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const gateway = "192.168.127.1"

func configureNetwork() error {
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("list interfaces: %w", err)
	}

	for _, link := range links {
		if link.Type() == "device" && link.Attrs().EncapType == "ether" {
			return configureEthernet(link)
		}
	}

	return nil
}

func configureEthernet(link netlink.Link) error {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("find loopback: %w", err)
	}

	if err := netlink.LinkSetUp(lo); err != nil {
		return fmt.Errorf("enable loopback: %w", err)
	}

	if err := netlink.LinkSetMTU(link, 1500); err != nil {
		return fmt.Errorf("set %s MTU: %w", link.Attrs().Name, err)
	}

	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("enable %s: %w", link.Attrs().Name, err)
	}

	if err := configureAddress(link, "192.168.127.2/24", gateway, 0); err != nil {
		return err
	}

	// Each VM has its own link, so its static address needs no duplicate address detection.
	err = configureAddress(link, "fd42:7362:7872::2/64", "fd42:7362:7872::1", unix.IFA_F_NODAD)
	if err != nil && !errors.Is(err, unix.EAFNOSUPPORT) && !errors.Is(err, unix.EOPNOTSUPP) {
		return err
	}

	if err := mountResolver(); err != nil {
		return fmt.Errorf("configure /etc/resolv.conf: %w", err)
	}

	return nil
}

func configureAddress(link netlink.Link, cidr, nextHop string, flags int) error {
	addr, err := netlink.ParseAddr(cidr)
	if err != nil {
		return fmt.Errorf("parse guest address: %w", err)
	}

	addr.Flags = flags
	if err := netlink.AddrReplace(link, addr); err != nil {
		return fmt.Errorf("assign %s to %s: %w", addr, link.Attrs().Name, err)
	}

	route := new(netlink.Route)

	route.LinkIndex, route.Gw = link.Attrs().Index, net.ParseIP(nextHop)
	if err := netlink.RouteReplace(route); err != nil {
		return fmt.Errorf("set default route via %s: %w", nextHop, err)
	}

	return nil
}

func mountResolver() error {
	const source = "/run/sbxr-resolv.conf"

	target := "/etc/resolv.conf"

	if info, err := os.Lstat("/etc"); err == nil && !info.IsDir() {
		return nil
	}

	// Only follow known resolver symlinks into the fresh /run tmpfs.
	if dest, err := os.Readlink(target); err == nil {
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(target), dest)
		}

		switch dest {
		case "/run/systemd/resolve/stub-resolv.conf", "/run/systemd/resolve/resolv.conf", "/run/resolvconf/resolv.conf":
			target = dest
		default:
			return nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // All guest users need DNS.
		return fmt.Errorf("prepare resolver directory: %w", err)
	}

	// Create only a missing mount point, never truncate an installed file.
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create resolver mount point: %w", err)
	}

	if file != nil {
		if err := file.Close(); err != nil {
			return fmt.Errorf("close resolver mount point: %w", err)
		}
	}

	info, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("inspect resolver mount point: %w", err)
	}

	if !info.Mode().IsRegular() {
		return nil
	}

	if err := os.WriteFile(source, []byte("nameserver "+gateway+"\n"), 0o644); err != nil { //nolint:gosec // All guest users need DNS.
		return fmt.Errorf("write volatile resolver configuration: %w", err)
	}

	if err := unix.Mount(source, target, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("mount resolver configuration: %w", err)
	}

	return nil
}
