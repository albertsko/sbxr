package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/protocol/stream"
)

func (m *machine) udpPort(ctx context.Context, socket net.PacketConn, port uint16) {
	var mu sync.Mutex

	peers := make(map[string]net.Conn)

	defer func() {
		mu.Lock()
		defer mu.Unlock()

		for _, c := range peers {
			_ = c.Close()
		}
	}()

	buf := make([]byte, 65535)
	for {
		n, addr, err := socket.ReadFrom(buf)
		if err != nil {
			return
		}

		key := addr.String()

		mu.Lock()

		c := peers[key]
		if c == nil && len(peers) < 128 {
			c, _ = m.openUDP(ctx, port)

			if c != nil {
				peers[key] = c

				m.activity(1)
				go func(up net.Conn) {
					defer m.activity(-1)
					defer func() { mu.Lock(); delete(peers, key); mu.Unlock(); _ = up.Close() }()

					sendReplies(up, socket, addr)
				}(c)
			}
		}
		mu.Unlock()

		if c != nil {
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			if err := stream.WriteDatagram(c, buf[:n]); err != nil {
				_ = c.Close()
			}
		}
	}
}

func (m *machine) openUDP(ctx context.Context, port uint16) (net.Conn, error) {
	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", filepath.Join(m.paths.Run, m.params.Name+".ports"))
	if err != nil {
		return nil, fmt.Errorf("dial UDP relay: %w", err)
	}

	header := [5]byte{0, 0, 2, 0, 0}
	binary.BigEndian.PutUint16(header[3:], port)

	if _, err := c.Write(header[:]); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("select UDP port: %w", err)
	}

	return c, nil
}

func sendReplies(up net.Conn, socket net.PacketConn, addr net.Addr) {
	reply := make([]byte, 65535)
	for {
		data, err := stream.ReadDatagram(up, reply)
		if err != nil {
			return
		}

		if _, err := socket.WriteTo(data, addr); err != nil {
			return
		}

		_ = up.SetDeadline(time.Now().Add(30 * time.Second))
	}
}
