package dockerproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
)

type proxyTunnel struct {
	client   net.Conn
	upstream net.Conn
}

type tunnelResult struct {
	err              error
	clientToUpstream bool
}

func (proxy *Proxy) serveTunnel(writer http.ResponseWriter, request *http.Request) {
	upstream, err := proxy.dialDocker(request.Context(), "", "")
	if err != nil {
		writeDockerError(writer, http.StatusBadGateway, err.Error())

		return
	}

	controller := http.NewResponseController(writer)

	// Do not close the tunnel from request cancellation: a valid client half-close triggers it.
	outgoing := request.Clone(request.Context())
	outgoing.RequestURI = ""
	outgoing.URL.Scheme = ""
	outgoing.URL.Host = ""

	outgoing.Host = request.Host
	outgoing.Close = false

	// Zero-length tunneled requests carry subsequent protocol bytes outside the HTTP body.
	if outgoing.ContentLength == 0 {
		outgoing.Body = nil
	}

	// Consume the HTTP body before hijacking. Reading the original body after Hijack is invalid.
	if err := outgoing.Write(upstream); err != nil {
		_ = upstream.Close()

		proxy.logger.DebugContext(request.Context(), "write tunneled Docker request", logKeyError, err)
		writeDockerError(writer, http.StatusBadGateway, "write tunneled Docker request: "+err.Error())

		return
	}

	client, buffered, err := controller.Hijack()
	if err != nil {
		_ = upstream.Close()

		writeDockerError(writer, http.StatusInternalServerError, "hijack tunneled Docker connection: "+err.Error())

		return
	}

	if input, ok := client.(*guestInput); ok {
		input.hijacked = true
	}

	tunnel := &proxyTunnel{
		client:   client,
		upstream: upstream,
	}
	defer proxy.activity.connection(client, http.StateClosed)

	if !proxy.addTunnel(tunnel) {
		_ = tunnel.close()

		return
	}
	defer proxy.removeTunnel(tunnel)
	defer func() { _ = tunnel.close() }()

	if err := buffered.Flush(); err != nil {
		proxy.logger.DebugContext(request.Context(), "flush tunneled Docker client", logKeyError, err)

		return
	}

	proxy.relayTunnel(request.Context(), tunnel, buffered.Reader)
}

func (proxy *Proxy) relayTunnel(
	ctx context.Context,
	tunnel *proxyTunnel,
	clientReader *bufio.Reader,
) {
	results := make(chan tunnelResult, 2)
	go func() {
		results <- tunnelResult{
			err:              relayHalf(tunnel.upstream, clientReader, tunnel.client),
			clientToUpstream: true,
		}
	}()
	go func() {
		results <- tunnelResult{
			err:              relayHalf(tunnel.client, tunnel.upstream, tunnel.upstream),
			clientToUpstream: false,
		}
	}()

	first := <-results

	input, framed := tunnel.client.(*guestInput)
	if first.clientToUpstream && first.err == nil && framed && input.inputEOF {
		// The EOF frame closed dockerd stdin, not stdout. A later physical close abandons both.
		done := make(chan struct{})
		go func() {
			defer close(done)

			_, _ = input.reader.ReadByte()
			_ = tunnel.close()
		}()

		defer func() {
			_ = tunnel.close()

			<-done
		}()
	} else if first.clientToUpstream && first.err == nil {
		closed, err := tunnelClientFullyClosed(tunnel.client)
		first.err = errors.Join(first.err, err)

		if closed {
			_ = tunnel.close()
		}
	}

	if first.err != nil {
		_ = tunnel.close()
	}

	second := <-results

	for _, result := range []tunnelResult{first, second} {
		if result.err == nil || errors.Is(result.err, net.ErrClosed) || ctx.Err() != nil {
			continue
		}

		proxy.logger.DebugContext(ctx, "relay tunneled Docker connection", logKeyError, result.err)
	}
}

func relayHalf(destination net.Conn, source io.Reader, sourceConn net.Conn) error {
	_, copyErr := io.Copy(destination, source)

	var closeErr error
	if writer, ok := destination.(interface{ CloseWrite() error }); ok {
		closeErr = errors.Join(closeErr, writer.CloseWrite())
	} else {
		// A connection without half-close support needs a full close to signal EOF.
		closeErr = errors.Join(closeErr, destination.Close())
	}

	if reader, ok := sourceConn.(interface{ CloseRead() error }); ok {
		closeErr = errors.Join(closeErr, reader.CloseRead())
	}

	if copyErr != nil {
		return fmt.Errorf("copy tunnel bytes: %w", copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("half-close tunnel: %w", closeErr)
	}

	return nil
}

func (proxy *Proxy) addTunnel(tunnel *proxyTunnel) bool {
	proxy.tunnelsMu.Lock()
	defer proxy.tunnelsMu.Unlock()

	if proxy.closing {
		return false
	}

	proxy.tunnels[tunnel] = struct{}{}
	proxy.tunnelsWG.Add(1)

	return true
}

func (proxy *Proxy) removeTunnel(tunnel *proxyTunnel) {
	proxy.tunnelsMu.Lock()
	defer proxy.tunnelsMu.Unlock()

	if _, ok := proxy.tunnels[tunnel]; !ok {
		return
	}

	delete(proxy.tunnels, tunnel)
	proxy.tunnelsWG.Done()
}

func (proxy *Proxy) beginTunnelShutdown() {
	proxy.tunnelsMu.Lock()
	proxy.closing = true

	tunnels := make([]*proxyTunnel, 0, len(proxy.tunnels))
	for tunnel := range proxy.tunnels {
		tunnels = append(tunnels, tunnel)
	}
	proxy.tunnelsMu.Unlock()

	for _, tunnel := range tunnels {
		_ = tunnel.close()
	}
}

func (tunnel *proxyTunnel) close() error {
	return errors.Join(tunnel.client.Close(), tunnel.upstream.Close())
}
