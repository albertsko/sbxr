package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/vm"
)

func portAddress(p vm.Port) string {
	return net.JoinHostPort(p.HostAddr, strconv.Itoa(int(p.HostPort)))
}

type publishedPorts struct {
	ctx     context.Context
	cancel  context.CancelFunc
	stack   *Stack
	mu      sync.Mutex
	sockets map[io.Closer]struct{}
	stopped bool
	workers sync.WaitGroup
	stop    sync.Once
}

type publishedListener struct {
	port   vm.Port
	socket io.Closer
}

// Publish binds the complete saved port set before the guest starts.
func (r *Runtime) Publish(ctx context.Context, ports []vm.Port) error {
	r.portsMu.Lock()
	defer r.portsMu.Unlock()

	if r.closed || r.ports != nil {
		return errors.New("network is closed or ports already published")
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("publish ports: %w", err)
	}

	relayCtx, cancel := context.WithCancel(ctx)
	p := &publishedPorts{
		ctx:     relayCtx,
		cancel:  cancel,
		stack:   r.stack,
		sockets: make(map[io.Closer]struct{}),
		mu:      sync.Mutex{},
		stopped: false,
		workers: sync.WaitGroup{},
		stop:    sync.Once{},
	}

	var listeners []publishedListener

	for _, saved := range ports {
		port, err := saved.Normalized()
		if err != nil {
			p.close()
			return fmt.Errorf("publish ports: %w", err)
		}

		socket, err := bindPublished(ctx, port)
		if err != nil {
			p.close()
			return err
		}

		p.track(socket)
		listeners = append(listeners, publishedListener{port: port, socket: socket})
	}

	if err := ctx.Err(); err != nil {
		p.close()
		return fmt.Errorf("publish ports: %w", err)
	}

	r.ports = p
	// All listeners are bound before any relay can accept a connection.
	for _, listener := range listeners {
		p.workers.Go(func() {
			switch socket := listener.socket.(type) {
			case *net.UDPConn:
				p.serveUDP(socket, listener.port.GuestPort)
			case net.Listener:
				p.serveTCP(socket, listener.port.GuestPort)
			}
		})
	}

	p.workers.Go(func() { <-p.ctx.Done(); p.shutdown() })

	return nil
}

func bindPublished(ctx context.Context, port vm.Port) (io.Closer, error) {
	var (
		socket io.Closer
		err    error
	)

	address := netip.MustParseAddr(port.HostAddr) // Publish supplies a normalized numeric address.

	network := port.Proto + "6"
	if address.Is4() {
		network = port.Proto + "4"
	}

	if port.Proto == udpTransport {
		socket, err = (&net.ListenConfig{}).ListenPacket(ctx, network, portAddress(port))
	} else {
		socket, err = (&net.ListenConfig{}).Listen(ctx, network, portAddress(port))
	}

	if err != nil {
		return nil, fmt.Errorf("publish %s %s: %w", port.Proto, portAddress(port), err)
	}

	return socket, nil
}

func (p *publishedPorts) track(socket io.Closer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.stopped {
		_ = socket.Close()
		return false
	}

	p.sockets[socket] = struct{}{}

	return true
}

func (p *publishedPorts) release(socket io.Closer) {
	_ = socket.Close()

	p.mu.Lock()
	delete(p.sockets, socket)
	p.mu.Unlock()
}

func (p *publishedPorts) shutdown() {
	p.stop.Do(func() {
		p.cancel()
		p.mu.Lock()
		defer p.mu.Unlock()

		p.stopped = true
		for socket := range p.sockets {
			_ = socket.Close()
		}
	})
}

func (p *publishedPorts) close() {
	if p == nil {
		return
	}

	p.shutdown()
	p.workers.Wait()
}

func (p *publishedPorts) serveTCP(listener net.Listener, port uint16) {
	for {
		host, err := listener.Accept()
		if err != nil {
			return
		}

		if !p.track(host) {
			return
		}

		p.workers.Go(func() {
			defer p.release(host)

			ctx, cancel := context.WithTimeout(p.ctx, p.stack.dialTimeout)
			defer cancel()

			guest, err := p.stack.DialGuest(ctx, "tcp", port)
			if err != nil {
				return
			}

			if !p.track(guest) {
				return
			}
			defer p.release(guest)

			p.stack.proxyTCP(guest, host)
		})
	}
}

type publishedUDPSession struct {
	conn net.Conn
	last time.Time
}

type publishedUDP struct {
	relay    *publishedPorts
	socket   *net.UDPConn
	port     uint16
	mu       sync.Mutex
	sessions map[netip.AddrPort]*publishedUDPSession
}

func (p *publishedPorts) serveUDP(socket *net.UDPConn, port uint16) {
	listener := &publishedUDP{
		relay:    p,
		socket:   socket,
		port:     port,
		sessions: make(map[netip.AddrPort]*publishedUDPSession),
		mu:       sync.Mutex{},
	}

	data := make([]byte, maxDNSMessageSize)
	for {
		n, peer, err := socket.ReadFromUDPAddrPort(data)
		if err != nil {
			return
		}

		listener.send(peer, data[:n])
	}
}

func (u *publishedUDP) send(peer netip.AddrPort, data []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()

	session := u.sessions[peer]
	if session == nil {
		conn, err := u.relay.stack.DialGuest(u.relay.ctx, udpTransport, u.port)
		if err != nil {
			return
		}

		if !u.relay.track(conn) {
			return
		}

		session = &publishedUDPSession{conn: conn, last: time.Now()}
		_ = session.conn.SetReadDeadline(session.last.Add(u.relay.stack.udpIdleTimeout))
		u.sessions[peer] = session
		u.relay.workers.Go(func() { u.replies(peer, session) })
	}

	session.last = time.Now()
	_ = session.conn.SetReadDeadline(session.last.Add(u.relay.stack.udpIdleTimeout))

	_ = session.conn.SetWriteDeadline(session.last.Add(u.relay.stack.dialTimeout))
	if _, err := session.conn.Write(data); err != nil {
		_ = session.conn.Close()
	}
}

func (u *publishedUDP) replies(peer netip.AddrPort, session *publishedUDPSession) {
	defer u.relay.release(session.conn)
	defer func() {
		u.mu.Lock()
		if u.sessions[peer] == session {
			delete(u.sessions, peer)
		}
		u.mu.Unlock()
	}()

	data := make([]byte, maxDNSMessageSize)
	for {
		n, err := session.conn.Read(data)

		u.mu.Lock()
		if err != nil {
			// A concurrent datagram can extend the deadline after Read reports the old timeout.
			var timeout net.Error

			retry := errors.As(err, &timeout) && timeout.Timeout() &&
				time.Since(session.last) < u.relay.stack.udpIdleTimeout
			if !retry && u.sessions[peer] == session {
				delete(u.sessions, peer)
			}
			u.mu.Unlock()

			if retry {
				continue
			}

			return
		}

		session.last = time.Now()
		_ = session.conn.SetReadDeadline(session.last.Add(u.relay.stack.udpIdleTimeout))
		u.mu.Unlock()

		if _, err := u.socket.WriteToUDPAddrPort(data[:n], peer); err != nil {
			return
		}
	}
}
