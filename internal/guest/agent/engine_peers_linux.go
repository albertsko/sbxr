package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const engineSocketName = "/run/sbxr/dockerd.sock"

// netlink(7) and linux/unix_diag.h define the native-endian request and attributes.
func enginePeerCount(ctx context.Context, systemctl string) (uint32, error) {
	pid, err := proxyMainPID(ctx, systemctl)
	if err != nil {
		return 0, err
	}

	sockets, err := proxySockets(pid)
	if err != nil {
		return 0, err
	}

	peers, err := unixEnginePeers(ctx)
	if err != nil {
		return 0, err
	}

	current, err := proxyMainPID(ctx, systemctl)
	if err != nil || current != pid {
		return 0, errors.New("engine proxy identity changed during peer inventory")
	}

	var direct uint32

	for _, peer := range peers {
		if !sockets[peer] {
			direct++
		}
	}

	return direct, nil
}

func proxyMainPID(ctx context.Context, systemctl string) (string, error) {
	raw, err := exec.CommandContext(ctx, systemctl, "show", "--value", "-p", "MainPID", "sbxr-docker-proxy.service").
		Output()
	if err != nil {
		return "", fmt.Errorf("read proxy main PID: %w", err)
	}

	pid := strings.TrimSpace(string(raw))
	if value, err := strconv.ParseUint(pid, 10, 31); err != nil || value == 0 {
		return "", errors.New("invalid Docker proxy PID")
	}

	return pid, nil
}

func proxySockets(pid string) (map[uint32]bool, error) {
	const procRoot = "/proc"

	path := filepath.Join(procRoot, pid, "fd")

	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("list Docker proxy descriptors: %w", err)
	}

	found := make(map[uint32]bool)

	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join(path, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read Docker proxy descriptor: %w", err)
		}

		inode, ok := strings.CutPrefix(link, "socket:[")
		if !ok {
			continue
		}

		value, err := strconv.ParseUint(strings.TrimSuffix(inode, "]"), 10, 32)
		if err != nil {
			return nil, fmt.Errorf("parse Docker proxy socket inode: %w", err)
		}

		found[uint32(value)] = true
	}

	return found, nil
}

func unixEnginePeers(ctx context.Context) ([]uint32, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		return nil, fmt.Errorf("open socket diagnostic netlink: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()

	if err := unix.SetsockoptTimeval(
		fd,
		unix.SOL_SOCKET,
		unix.SO_RCVTIMEO,
		&unix.Timeval{Sec: 1, Usec: 0},
	); err != nil {
		return nil, fmt.Errorf("set socket diagnostic timeout: %w", err)
	}

	const header = unix.NLMSG_HDRLEN

	var request [header + 24]byte

	order := binary.NativeEndian
	order.PutUint32(request[:4], uint32(len(request)))
	order.PutUint16(request[4:6], unix.SOCK_DIAG_BY_FAMILY)
	order.PutUint16(request[6:8], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	order.PutUint32(request[8:12], 1)
	request[header] = unix.AF_UNIX
	order.PutUint32(request[header+4:], ^uint32(0))
	order.PutUint32(request[header+12:], 1|4) // UDIAG_SHOW_NAME | UDIAG_SHOW_PEER

	kernel := &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Pad: 0, Pid: 0, Groups: 0}
	if err := unix.Sendto(fd, request[:], 0, kernel); err != nil {
		return nil, fmt.Errorf("request Unix socket inventory: %w", err)
	}

	return receiveEnginePeers(ctx, fd)
}

func receiveEnginePeers(ctx context.Context, fd int) ([]uint32, error) {
	buf := make([]byte, 64<<10)

	var peers []uint32

	for total := 0; total < 8<<20; {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("collect Unix socket inventory: %w", err)
		}

		n, _, flags, from, err := unix.Recvmsg(fd, buf, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("receive Unix socket inventory: %w", err)
		}

		src, ok := from.(*unix.SockaddrNetlink)
		if !ok || src.Pid != 0 || n == 0 || flags&unix.MSG_TRUNC != 0 {
			return nil, errors.New("incomplete Unix socket dump")
		}

		total += n

		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return nil, fmt.Errorf("decode socket inventory: %w", err)
		}

		for _, msg := range msgs {
			done, err := collectPeerMessage(msg, &peers)
			if err != nil || done {
				return peers, err
			}
		}
	}

	return nil, errors.New("socket inventory exceeded byte limit")
}

func collectPeerMessage(msg syscall.NetlinkMessage, peers *[]uint32) (bool, error) {
	if msg.Header.Seq != 1 || msg.Header.Flags&unix.NLM_F_DUMP_INTR != 0 {
		return false, errors.New("interrupted socket dump")
	}

	switch msg.Header.Type {
	case unix.NLMSG_DONE:
		if len(msg.Data) != 0 && (len(msg.Data) < 4 || binary.NativeEndian.Uint32(msg.Data) != 0) {
			return false, errors.New("incomplete socket inventory")
		}

		return true, nil
	case unix.SOCK_DIAG_BY_FAMILY:
		peer, matched, err := decodeEnginePeer(msg.Data)
		if err != nil {
			return false, err
		}

		if matched {
			*peers = append(*peers, peer)
		}

		return false, nil
	default:
		return false, fmt.Errorf("unexpected socket diagnostic message %d", msg.Header.Type)
	}
}

func decodeEnginePeer(data []byte) (uint32, bool, error) {
	if len(data) < 16 || data[0] != unix.AF_UNIX {
		return 0, false, errors.New("invalid Unix socket diagnostic record")
	}

	if data[2] != 1 { // TCP_ESTABLISHED also denotes connected Unix stream sockets.
		return 0, false, nil
	}

	var (
		matched bool
		inode   uint32
	)

	for attrs := data[16:]; len(attrs) > 0; {
		if len(attrs) < 4 {
			return 0, false, errors.New("truncated socket attribute")
		}

		n := int(binary.NativeEndian.Uint16(attrs))

		next := (n + 3) &^ 3
		if n < 4 || next > len(attrs) {
			return 0, false, errors.New("invalid socket attribute length")
		}

		switch binary.NativeEndian.Uint16(attrs[2:]) {
		case 0: // UNIX_DIAG_NAME
			matched = string(bytes.TrimSuffix(attrs[4:n], []byte{0})) == engineSocketName
		case 2: // UNIX_DIAG_PEER
			if n != 8 {
				return 0, false, errors.New("invalid socket peer inode")
			}

			inode = binary.NativeEndian.Uint32(attrs[4:n])
		}

		attrs = attrs[next:]
	}

	return inode, matched, nil // A named endpoint with no identifiable peer is counted as direct.
}
