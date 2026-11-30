package publish

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

func (b *bindingState) acceptTCP(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}

		relay := &tcpRelay{
			host:  conn,
			guest: nil,
			once:  sync.Once{},
		}

		b.mu.Lock()
		if b.closing {
			b.mu.Unlock()
			relay.close()

			return
		}

		release := b.publisher.acquireActivity("published_tcp")
		if release == nil {
			b.mu.Unlock()
			relay.close()

			continue
		}

		b.tcpRelays[relay] = struct{}{}
		b.wg.Add(1)
		b.mu.Unlock()

		go func() {
			defer b.wg.Done()
			defer release()

			b.serveTCP(relay)
		}()
	}
}

func (b *bindingState) serveTCP(relay *tcpRelay) {
	defer func() {
		relay.close()
		b.mu.Lock()
		delete(b.tcpRelays, relay)
		b.mu.Unlock()
	}()

	dialCtx, cancel := context.WithTimeout(b.ctx, b.publisher.guestDialTimeout)
	guest, err := b.publisher.dialGuest(dialCtx, "tcp", b.hostPort)

	cancel()

	if err != nil {
		b.publisher.logger.Debug(
			"dial published guest TCP port",
			logKeyHostPort,
			b.hostPort,
			logKeyContainerPort,
			b.containerPort,
			logKeyError,
			err,
		)

		return
	}

	b.mu.Lock()
	if b.closing {
		b.mu.Unlock()

		_ = guest.Close()

		return
	}

	relay.guest = guest
	b.mu.Unlock()

	done := make(chan struct{}, 2)
	go copyTCP(guest, relay.host, done)
	go copyTCP(relay.host, guest, done)

	<-done

	select {
	case <-done:
	case <-b.ctx.Done():
		relay.close()
		<-done
	}
}

func copyTCP(destination, source net.Conn, done chan<- struct{}) {
	_, _ = io.Copy(destination, source)
	if closeWriter, ok := destination.(interface{ CloseWrite() error }); ok {
		_ = closeWriter.CloseWrite()
	}

	done <- struct{}{}
}

func (b *bindingState) receiveUDP(socketIndex int, socket net.PacketConn) {
	buf := make([]byte, maxDatagramSize)

	for {
		n, client, err := socket.ReadFrom(buf)
		if err != nil {
			return
		}

		session, err := b.sessionFor(socketIndex, socket, client)
		if err != nil {
			b.publisher.logger.Debug(
				"dial published guest UDP port",
				logKeyHostPort,
				b.hostPort,
				logKeyContainerPort,
				b.containerPort,
				logKeyError,
				err,
			)

			continue
		}

		session.touch(b.publisher.udpIdleTimeout)

		written, err := session.guest.Write(buf[:n])
		if err != nil || written != n {
			b.dropSession(session)
		}

		session.writes.Done()
	}
}

func (b *bindingState) sessionFor(
	socketIndex int,
	socket net.PacketConn,
	client net.Addr,
) (*udpSession, error) {
	key := udpSessionKey{socket: socketIndex, client: client.String()}

	b.mu.Lock()
	if session := b.udpSessions[key]; session != nil {
		session.writes.Add(1)
		b.mu.Unlock()

		return session, nil
	}

	if b.closing {
		b.mu.Unlock()

		return nil, net.ErrClosed
	}

	if len(b.udpSessions) >= b.publisher.maxUDPSessions {
		b.mu.Unlock()

		return nil, errTooManyUDPSessions
	}
	b.mu.Unlock()

	release := b.publisher.acquireActivity("published_udp")
	if release == nil {
		return nil, net.ErrClosed
	}

	dialCtx, cancel := context.WithTimeout(b.ctx, b.publisher.guestDialTimeout)
	guest, err := b.publisher.dialGuest(dialCtx, "udp", b.hostPort)

	cancel()

	if err != nil {
		release()
		return nil, err
	}

	session := &udpSession{
		writes: sync.WaitGroup{},
		key:    key,
		socket: socket,
		client: client,
		guest:  guest,
		once:   sync.Once{},
	}
	session.touch(b.publisher.udpIdleTimeout)

	b.mu.Lock()
	if b.closing {
		b.mu.Unlock()
		session.close()
		release()

		return nil, net.ErrClosed
	}

	b.udpSessions[key] = session
	session.writes.Add(1)
	b.wg.Add(1)
	b.mu.Unlock()

	go func() {
		defer b.wg.Done()
		defer release()

		b.sendUDPResponses(session)
		session.writes.Wait()
	}()

	return session, nil
}

func (b *bindingState) sendUDPResponses(session *udpSession) {
	defer b.dropSession(session)

	buf := make([]byte, maxDatagramSize)
	for {
		n, err := session.guest.Read(buf)
		if err != nil {
			return
		}

		session.touch(b.publisher.udpIdleTimeout)

		written, err := session.socket.WriteTo(buf[:n], session.client)
		if err != nil || written != n {
			return
		}
	}
}

func (b *bindingState) dropSession(session *udpSession) {
	b.mu.Lock()
	if b.udpSessions[session.key] == session {
		delete(b.udpSessions, session.key)
	}

	b.mu.Unlock()
	session.close()
}

func (s *udpSession) touch(idleTimeout time.Duration) {
	_ = s.guest.SetReadDeadline(time.Now().Add(idleTimeout))
}
