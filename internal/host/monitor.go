package host

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/albertsko/sbxr/internal/protocol/stream"
)

type publishedPort struct {
	number   uint16
	protocol string
}

type container struct {
	Ports []struct {
		PublicPort uint16
		Type       string
	}
}

func containers(ctx context.Context, socket string) ([]container, error) {
	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect Docker API: %w", err)
	}

	defer func() { _ = c.Close() }()

	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, fmt.Errorf("set Docker deadline: %w", err)
	}

	if err := stream.Send(c, strings.NewReader("GET /containers/json HTTP/1.0\r\nHost: docker\r\n\r\n")); err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return nil, fmt.Errorf("read Docker response: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list containers: %s", resp.Status)
	}

	var rows []container
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rows); err != nil {
		return nil, fmt.Errorf("read container list: %w", err)
	}

	return rows, nil
}

func (m *machine) monitor(ctx context.Context, done <-chan struct{}) {
	published := make(map[publishedPort][]io.Closer)
	defer func() {
		for _, ls := range published {
			for _, l := range ls {
				_ = l.Close()
			}
		}
	}()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-tick.C:
		}

		rows, err := containers(ctx, filepath.Join(m.paths.Run, m.params.Name+".vm"))
		if err != nil {
			continue
		}

		m.syncPorts(ctx, rows, published)

		if len(rows) == 0 {
			m.idle(ctx, done)
		} else {
			m.mu.Lock()
			m.last = time.Now()
			m.mu.Unlock()
		}
	}
}

func (m *machine) idle(ctx context.Context, done <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.active != 0 || m.stopping != nil {
		return
	}

	shutdown := time.Since(m.last) >= time.Duration(m.params.IdleSeconds)*time.Second
	if !shutdown && (m.reclaimed || time.Since(m.last) < 8*time.Second) {
		return
	}

	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", filepath.Join(m.paths.Run, m.params.Name+".ports"))
	if err != nil {
		return
	}

	defer func() { _ = c.Close() }()

	if !shutdown {
		if _, err := c.Write([]byte{0, 0, 1}); err == nil {
			m.reclaimed = true
		}

		return
	}

	if _, err := c.Write([]byte{0, 0, 0}); err != nil {
		return
	}

	m.stopping = done
}

func (m *machine) publish(ctx context.Context, port publishedPort) ([]io.Closer, error) {
	var lc net.ListenConfig

	ls := make([]io.Closer, 0, 2)

	for _, addr := range []string{"127.0.0.1", "::1"} {
		address := net.JoinHostPort(addr, strconv.Itoa(int(port.number)))

		var (
			l   io.Closer
			err error
		)

		if port.protocol == "udp" {
			var packet net.PacketConn

			packet, err = lc.ListenPacket(ctx, "udp", address)
			if err == nil {
				l = packet
				go m.udpPort(ctx, packet, port.number)
			}
		} else {
			var listener net.Listener

			listener, err = lc.Listen(ctx, "tcp", address)
			if err == nil {
				l = listener
				go m.tcpPort(ctx, listener, port.number)
			}
		}

		if err != nil {
			for _, l := range ls {
				_ = l.Close()
			}

			return nil, fmt.Errorf("bind loopback: %w", err)
		}

		ls = append(ls, l)
	}

	return ls, nil
}

func (m *machine) tcpPort(ctx context.Context, l net.Listener, port uint16) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}

		go m.forwardPort(ctx, c, port)
	}
}

func (m *machine) forwardPort(ctx context.Context, c net.Conn, port uint16) {
	defer func() { _ = c.Close() }()

	m.activity(1)
	defer m.activity(-1)

	var d net.Dialer

	up, err := d.DialContext(ctx, "unix", filepath.Join(m.paths.Run, m.params.Name+".ports"))
	if err != nil {
		return
	}

	defer func() { _ = up.Close() }()

	var header [2]byte
	binary.BigEndian.PutUint16(header[:], port)

	if _, err := up.Write(header[:]); err != nil {
		return
	}

	bridge(c, up)
}

func (m *machine) activity(delta int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.active += delta

	m.reclaimed = false
	if m.active < 0 {
		panic("negative host connection count")
	}

	m.last = time.Now()
}

func bridge(c, b net.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)

		if err := stream.Send(b, c); err != nil {
			_ = b.Close()
		}
	}()

	_, _ = io.Copy(c, b)
	_ = c.Close()
	_ = b.Close()

	<-done
}

var errStopping = errors.New("timed out waiting for idle VM shutdown")

func (m *machine) stop(ctx context.Context) error {
	m.mu.Lock()
	if m.worker == nil {
		m.mu.Unlock()
		return nil
	}

	done := m.done
	if m.stopping == nil {
		var d net.Dialer

		c, err := d.DialContext(ctx, "unix", filepath.Join(m.paths.Run, m.params.Name+".ports"))
		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("open shutdown channel: %w", err)
		}

		_, err = c.Write([]byte{0, 0, 0})
		_ = c.Close()

		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("request shutdown: %w", err)
		}

		m.stopping = done
	}
	m.mu.Unlock()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for shutdown: %w", ctx.Err())
	case <-time.After(time.Minute):
		return errStopping
	}
}

func (m *machine) syncPorts(ctx context.Context, rows []container, published map[publishedPort][]io.Closer) {
	wanted := make(map[publishedPort]bool)

	for _, row := range rows {
		for _, p := range row.Ports {
			if (p.Type == "tcp" || p.Type == "udp") && p.PublicPort > 0 {
				wanted[publishedPort{number: p.PublicPort, protocol: p.Type}] = true
			}
		}
	}

	for port, ls := range published {
		if wanted[port] {
			continue
		}

		for _, l := range ls {
			_ = l.Close()
		}

		delete(published, port)
	}

	var issues []string

	for port := range wanted {
		if len(published[port]) != 0 {
			continue
		}

		ls, err := m.publish(ctx, port)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%d/%s: %v", port.number, port.protocol, err))
			continue
		}

		published[port] = ls
	}

	slices.Sort(issues)
	m.mu.Lock()
	m.portErrors = issues
	m.mu.Unlock()
}
