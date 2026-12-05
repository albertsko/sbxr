// Package testnet runs the real network services used by the e2e suite.
package testnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
	"github.com/miekg/dns"
	quic "github.com/quic-go/quic-go"
	"golang.org/x/sys/unix"
)

const (
	Zone = "e2e.sbxr.test." // Zone is the authoritative suffix served by Network.

	HTTPSName = "https." + Zone
	DoHName   = "doh." + Zone
	DoTName   = "dot." + Zone
	QUICName  = "quic." + Zone

	httpBody  = "sbxr-e2e-http-ok"
	httpsBody = "sbxr-e2e-https-ok"
)

// Addresses lists every test service endpoint.
type Addresses struct {
	HTTP  string
	HTTPS string
	DNS   string
	DoH   string
	DoT   string
	QUIC  string
}

// Network owns the test CA and all real test services.
type Network struct {
	HostIP    string
	Addresses Addresses
	CAPEM     []byte

	services     []service
	dnsHold      atomic.Pointer[dnsReplyHold]
	httpsService service
	httpsLease   *os.File

	httpsMu       sync.Mutex
	httpsHeader   string
	httpsValue    string
	httpsRequests chan HTTPSObservation
	httpsClosed   chan struct{}
}

// StartSuite waits for the physical HTTPS endpoint before starting the fixture's readiness clock.
func StartSuite(ctx context.Context, hostIP string) (*Network, error) {
	var lease *os.File

	if os.Getenv("SBXR_E2E_HTTPS_LOCK") == "1" {
		dir, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("locate fixture lease directory: %w", err)
		}

		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, fmt.Errorf("open fixture lease directory: %w", err)
		}
		defer func() { _ = root.Close() }()

		file, err := root.OpenFile("sbxr-e2e-https.lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open HTTPS fixture lease: %w", err)
		}

		if err := reserveHTTPS(ctx, file); err != nil {
			_ = file.Close()

			return nil, fmt.Errorf("reserve HTTPS fixture: %w", err)
		}

		lease = file
	}

	readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	network, err := Start(readyCtx, hostIP)
	if err != nil {
		if lease != nil {
			_ = lease.Close()
		}

		return nil, err
	}

	network.httpsLease = lease

	return network, nil
}

// A competing VM suite may hold port 443 through its serial tests.
func reserveHTTPS(ctx context.Context, file *os.File) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for HTTPS lease: %w", err)
		}

		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("lock HTTPS lease: %w", err)
		}

		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// HTTPSObservation is bounded fixture metadata that never contains a credential value.
type HTTPSObservation struct {
	Protocol          string
	CredentialPresent bool
	CredentialMatches bool
}

type service interface {
	close(context.Context) error
}

type httpService struct {
	server *http.Server
	done   <-chan error
}

type dnsService struct {
	server *dns.Server
	done   <-chan error
}

type quicService struct {
	cancel   context.CancelFunc
	listener *quic.Listener
	done     <-chan error
}

type physicalIPListener struct {
	listener  net.Listener
	address   *net.TCPAddr
	allowedIP net.IP
}

// Start binds every service to hostIP. hostIP must be a non-loopback IPv4 address.
func Start(ctx context.Context, hostIP string) (*Network, error) {
	ip := net.ParseIP(hostIP)
	if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return nil, fmt.Errorf("test network requires a non-loopback IPv4 address, got %q", hostIP)
	}

	certificate, caPEM, err := generateCertificate(ip)
	if err != nil {
		return nil, err
	}

	tlsConfig := &tls.Config{ //nolint:exhaustruct_v5 // The fixture needs only its certificate, ALPNs, and TLS floor.
		Certificates: []tls.Certificate{certificate},
		NextProtos:   []string{"h2", "http/1.1"},
		MinVersion:   tls.VersionTLS13,
	}
	handler := dns.HandlerFunc(answer(hostIP))

	network := &Network{
		HostIP:        hostIP,
		Addresses:     Addresses{},
		CAPEM:         caPEM,
		services:      nil,
		httpsService:  nil,
		httpsLease:    nil,
		dnsHold:       atomic.Pointer[dnsReplyHold]{},
		httpsMu:       sync.Mutex{},
		httpsHeader:   "",
		httpsValue:    "",
		httpsRequests: make(chan HTTPSObservation, 16),
		httpsClosed:   make(chan struct{}, 16),
	}
	ready := false

	defer func() {
		if !ready {
			closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = network.Close(closeCtx)

			cancel()
		}
	}()

	network.Addresses.HTTP, err = network.startHTTP(
		ctx,
		hostIP,
		"0",
		false,
		tlsConfig,
		http.HandlerFunc(serveHTTP),
		nil,
	)
	if err != nil {
		return nil, err
	}

	network.Addresses.HTTPS, err = network.startHTTP(
		ctx,
		hostIP,
		"443",
		true,
		tlsConfig,
		http.HandlerFunc(network.serveHTTPS),
		network.recordHTTPSConnectionState,
	)
	if err != nil {
		return nil, err
	}

	network.Addresses.DoH, err = network.startHTTP(
		ctx,
		hostIP,
		"0",
		true,
		tlsConfig,
		dohHandler(handler),
		nil,
	)
	if err != nil {
		return nil, err
	}

	network.Addresses.DoT, err = network.startDoT(ctx, hostIP, tlsConfig, handler)
	if err != nil {
		return nil, err
	}

	network.Addresses.DNS, err = network.startDNS(ctx, hostIP, network.delayDNSReply(handler))
	if err != nil {
		return nil, err
	}

	network.Addresses.QUIC, err = network.startQUIC(ctx, hostIP, tlsConfig)
	if err != nil {
		return nil, err
	}

	if err := network.Probe(ctx); err != nil {
		return nil, err
	}

	network.ClearHTTPSRequests()

	ready = true

	return network, nil
}

// ClearHTTPSRequests discards fixture request notifications recorded so far.
func (network *Network) ClearHTTPSRequests() {
	drainSignals(network.httpsRequests)
	drainSignals(network.httpsClosed)
}

func drainSignals[T any](signals <-chan T) {
	for {
		select {
		case <-signals:
		default:
			return
		}
	}
}

// WaitForHTTPSRequest waits until the HTTPS fixture receives a request.
func (network *Network) WaitForHTTPSRequest(ctx context.Context) error {
	select {
	case <-network.httpsRequests:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for HTTPS fixture request: %w", ctx.Err())
	}
}

// WaitForHTTPSClose waits until the HTTPS fixture observes a closed connection.
func (network *Network) WaitForHTTPSClose(ctx context.Context) error {
	select {
	case <-network.httpsClosed:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for HTTPS fixture connection close: %w", ctx.Err())
	}
}

// ExpectHTTPSCredential configures one exact header comparison without recording its value.
func (network *Network) ExpectHTTPSCredential(header, value string) {
	network.httpsMu.Lock()
	network.httpsHeader = header
	network.httpsValue = value
	network.httpsMu.Unlock()
}

// WaitForHTTPSObservation waits for bounded metadata about one fixture request.
func (network *Network) WaitForHTTPSObservation(ctx context.Context) (HTTPSObservation, error) {
	select {
	case observation := <-network.httpsRequests:
		return observation, nil
	case <-ctx.Done():
		return HTTPSObservation{}, fmt.Errorf("wait for HTTPS fixture observation: %w", ctx.Err())
	}
}

// Close stops every test service.
func (network *Network) Close(ctx context.Context) error {
	closeErr := network.ReleaseHTTPS(ctx)

	for _, runningService := range slices.Backward(network.services) {
		if err := runningService.close(ctx); err != nil {
			closeErr = errors.Join(closeErr, err)
		}
	}

	network.services = nil

	return closeErr
}

// ReleaseHTTPS returns physical port 443 once the serial suite no longer needs it.
func (network *Network) ReleaseHTTPS(ctx context.Context) error {
	if network.httpsService == nil {
		return nil
	}

	err := network.httpsService.close(ctx)
	network.httpsService = nil

	if network.httpsLease != nil {
		err = errors.Join(err, network.httpsLease.Close())
		network.httpsLease = nil
	}

	return err
}

// Probe reaches every service once from the physical host.
func (network *Network) Probe(ctx context.Context) error {
	probes := []struct {
		name    string
		options testclient.Options
		check   func(testclient.Result) bool
	}{
		{
			name:    "plain HTTP",
			options: clientOptions(testclient.ModeHTTP, network.Addresses.HTTP, "", "http."+Zone, nil),
			check: func(result testclient.Result) bool {
				return result.Status == http.StatusOK && result.Body == httpBody
			},
		},
		{
			name: "HTTPS",
			options: clientOptions(
				testclient.ModeHTTPS,
				network.Addresses.HTTPS,
				strings.TrimSuffix(HTTPSName, "."),
				strings.TrimSuffix(HTTPSName, "."),
				network.CAPEM,
			),
			check: func(result testclient.Result) bool {
				return result.Status == http.StatusOK && result.Body == httpsBody
			},
		},
		{
			name:    "DoH without SNI",
			options: clientOptions(testclient.ModeDoH, network.Addresses.DoH, "", "", network.CAPEM),
			check: func(result testclient.Result) bool {
				return result.Status == http.StatusOK && len(result.Body) != 0
			},
		},
		{
			name: "DoT",
			options: clientOptions(
				testclient.ModeDoT,
				network.Addresses.DoT,
				strings.TrimSuffix(DoTName, "."),
				"",
				network.CAPEM,
			),
			check: func(result testclient.Result) bool {
				return strings.Contains(result.Body, "answer."+Zone)
			},
		},
		{
			name: "QUIC",
			options: clientOptions(
				testclient.ModeQUIC,
				network.Addresses.QUIC,
				strings.TrimSuffix(QUICName, "."),
				"",
				network.CAPEM,
			),
			check: func(result testclient.Result) bool {
				return result.Body == "quic-ok"
			},
		},
	}

	for _, probe := range probes {
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		result, err := testclient.Run(probeCtx, probe.options)

		cancel()

		if err != nil {
			return fmt.Errorf("probe %s: %w", probe.name, err)
		}

		if !probe.check(result) {
			return fmt.Errorf("probe %s returned unexpected result: %+v", probe.name, result)
		}
	}

	for _, networkType := range []string{"udp", "tcp"} {
		client := &dns.Client{ //nolint:exhaustruct_v5 // The probe needs only a transport and overall timeout.
			Net:     networkType,
			Timeout: 5 * time.Second,
		}
		query := new(dns.Msg)
		query.SetQuestion("answer."+Zone, dns.TypeA)

		response, _, err := client.ExchangeContext(ctx, query, network.Addresses.DNS)
		if err != nil {
			return fmt.Errorf("probe authoritative DNS over %s: %w", networkType, err)
		}

		if response.Rcode != dns.RcodeSuccess || len(response.Answer) != 1 {
			return fmt.Errorf(
				"probe authoritative DNS over %s returned %s with %d answers",
				networkType,
				dns.RcodeToString[response.Rcode],
				len(response.Answer),
			)
		}
	}

	return nil
}

func clientOptions(mode, address, name, host string, caPEM []byte) testclient.Options {
	return testclient.Options{
		Mode:    mode,
		Address: address,
		Name:    name,
		Host:    host,
		Path:    "",
		CAPEM:   caPEM,
		ECH:     false,
		CID:     0,
		Port:    0,
		Payload: "",
	}
}

// PhysicalHostIP returns a private, non-loopback IPv4 address of this machine.
func PhysicalHostIP(ctx context.Context) (string, error) {
	dialer := net.Dialer{}

	connection, err := dialer.DialContext(ctx, "udp4", "192.0.2.1:80")
	if err == nil {
		defer func() {
			_ = connection.Close()
		}()

		address, ok := connection.LocalAddr().(*net.UDPAddr)
		if ok && address.IP.IsPrivate() && !address.IP.IsLoopback() {
			return address.IP.String(), nil
		}
	}

	addresses, interfacesErr := net.InterfaceAddrs()
	if interfacesErr != nil {
		return "", fmt.Errorf("list physical host addresses: %w", interfacesErr)
	}

	for _, address := range addresses {
		ip, _, parseErr := net.ParseCIDR(address.String())
		if parseErr == nil && ip.To4() != nil && ip.IsPrivate() && !ip.IsLoopback() {
			return ip.String(), nil
		}
	}

	return "", errors.New("no non-loopback private IPv4 address found")
}

func (network *Network) startHTTP(
	ctx context.Context,
	hostIP string,
	port string,
	encrypted bool,
	tlsConfig *tls.Config,
	handler http.Handler,
	connectionState func(net.Conn, http.ConnState),
) (string, error) {
	listener, err := listenTCPPort(ctx, hostIP, port)
	if err != nil {
		return "", err
	}

	if encrypted {
		listener = tls.NewListener(listener, tlsConfig.Clone())
	}

	//nolint:exhaustruct_v5 // HTTP defaults are intentional except for bounded fixture timeouts.
	server := &http.Server{
		Handler:           handler,
		ReadTimeout:       10 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		ConnState:         connectionState,
	}
	done := make(chan error, 1)

	go func() {
		done <- server.Serve(listener)
	}()

	service := &httpService{server: server, done: done}
	if port == "443" {
		network.httpsService = service
	} else {
		network.services = append(network.services, service)
	}

	return listener.Addr().String(), nil
}

func (network *Network) startDoT(
	ctx context.Context,
	hostIP string,
	tlsConfig *tls.Config,
	handler dns.Handler,
) (string, error) {
	listener, err := listenTCP(ctx, hostIP)
	if err != nil {
		return "", err
	}

	tlsListener := tls.NewListener(listener, tlsConfig.Clone())
	//nolint:exhaustruct_v5 // The fixture supplies an activated TLS listener and bounded timeouts.
	server := &dns.Server{
		Listener:     tlsListener,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	done := make(chan error, 1)

	go func() {
		done <- server.ActivateAndServe()
	}()

	network.services = append(network.services, &dnsService{server: server, done: done})

	return listener.Addr().String(), nil
}

// AddResolver starts another authoritative TCP/UDP server for the suite zone.
func (network *Network) AddResolver(ctx context.Context, address string) (string, error) {
	return network.startDNS(ctx, network.HostIP, dns.HandlerFunc(answer(address)))
}

func (network *Network) startDNS(ctx context.Context, hostIP string, handler dns.Handler) (string, error) {
	listener, err := listenTCP(ctx, hostIP)
	if err != nil {
		return "", err
	}

	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		_ = listener.Close()

		return "", fmt.Errorf("parse authoritative DNS address: %w", err)
	}

	listenConfig := net.ListenConfig{}

	packetConnection, err := listenConfig.ListenPacket(ctx, "udp4", net.JoinHostPort(hostIP, port))
	if err != nil {
		_ = listener.Close()

		return "", fmt.Errorf("listen for authoritative DNS UDP: %w", err)
	}

	tcpServer := &dns.Server{ //nolint:exhaustruct_v5 // The fixture supplies one activated TCP listener.
		Listener:     listener,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	udpServer := &dns.Server{ //nolint:exhaustruct_v5 // The fixture supplies one activated UDP socket.
		PacketConn:   packetConnection,
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	tcpDone := make(chan error, 1)
	udpDone := make(chan error, 1)

	go func() {
		tcpDone <- tcpServer.ActivateAndServe()
	}()
	go func() {
		udpDone <- udpServer.ActivateAndServe()
	}()

	network.services = append(
		network.services,
		&dnsService{server: tcpServer, done: tcpDone},
		&dnsService{server: udpServer, done: udpDone},
	)

	return listener.Addr().String(), nil
}

func (network *Network) startQUIC(ctx context.Context, hostIP string, tlsConfig *tls.Config) (string, error) {
	listenConfig := net.ListenConfig{}

	packetConnection, err := listenConfig.ListenPacket(ctx, "udp4", net.JoinHostPort(hostIP, "0"))
	if err != nil {
		return "", fmt.Errorf("listen for QUIC: %w", err)
	}

	quicTLS := tlsConfig.Clone()
	quicTLS.NextProtos = []string{"sbxr-e2e"}

	listener, err := quic.Listen(packetConnection, quicTLS, nil)
	if err != nil {
		_ = packetConnection.Close()

		return "", fmt.Errorf("start QUIC listener: %w", err)
	}

	serveCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- serveQUIC(serveCtx, listener)
	}()

	network.services = append(network.services, &quicService{cancel: cancel, listener: listener, done: done})

	return packetConnection.LocalAddr().String(), nil
}

func serveHTTP(response http.ResponseWriter, _ *http.Request) {
	response.Header().Set("Content-Type", "text/plain")
	response.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(response, httpBody)
}

func (network *Network) serveHTTPS(response http.ResponseWriter, request *http.Request) {
	network.httpsMu.Lock()
	header := network.httpsHeader
	value := network.httpsValue
	network.httpsMu.Unlock()

	values := request.Header.Values(header)
	observation := HTTPSObservation{
		Protocol:          request.Proto,
		CredentialPresent: len(values) != 0,
		CredentialMatches: header != "" && len(values) == 1 && values[0] == value,
	}

	select {
	case network.httpsRequests <- observation:
	default:
	}

	if request.URL.Path == "/redirect" {
		response.Header().Set("Location", "https://redirect.invalid/")
		response.WriteHeader(http.StatusFound)

		return
	}

	response.Header().Set("Content-Type", "text/plain")
	response.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(response, httpsBody)
}

func (network *Network) recordHTTPSConnectionState(_ net.Conn, state http.ConnState) {
	if state != http.StateClosed {
		return
	}

	select {
	case network.httpsClosed <- struct{}{}:
	default:
	}
}

func dohHandler(handler dns.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		wire, err := readDoHQuery(request)
		if err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)

			return
		}

		query := new(dns.Msg)
		if err := query.Unpack(wire); err != nil {
			http.Error(response, "invalid DNS message", http.StatusBadRequest)

			return
		}

		writer := &dohWriter{message: nil}
		handler.ServeDNS(writer, query)

		if writer.message == nil {
			http.Error(response, "DNS handler returned no message", http.StatusInternalServerError)

			return
		}

		wire, err = writer.message.Pack()
		if err != nil {
			http.Error(response, "encode DNS response", http.StatusInternalServerError)

			return
		}

		response.Header().Set("Content-Type", "application/dns-message")
		response.WriteHeader(http.StatusOK)
		_, _ = response.Write(wire)
	})
}

func readDoHQuery(request *http.Request) ([]byte, error) {
	if request.Method == http.MethodGet {
		value := request.URL.Query().Get("dns")
		if value == "" {
			return nil, errors.New("missing dns query parameter")
		}

		wire, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil {
			return nil, fmt.Errorf("decode dns query parameter: %w", err)
		}

		return wire, nil
	}

	if request.Method != http.MethodPost {
		return nil, fmt.Errorf("unsupported DoH method %s", request.Method)
	}

	wire, err := io.ReadAll(io.LimitReader(request.Body, 65536))
	if err != nil {
		return nil, fmt.Errorf("read DoH request: %w", err)
	}

	return wire, nil
}

type dohWriter struct {
	message *dns.Msg
}

func (writer *dohWriter) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (writer *dohWriter) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (writer *dohWriter) Close() error                     { return nil }
func (writer *dohWriter) TsigStatus() error                { return nil }
func (writer *dohWriter) TsigTimersOnly(bool)              {}
func (writer *dohWriter) Hijack()                          {}
func (writer *dohWriter) Write(buffer []byte) (int, error) { return len(buffer), nil }
func (writer *dohWriter) WriteMsg(message *dns.Msg) error {
	writer.message = message.Copy()
	return nil
}

func answer(hostIP string) func(dns.ResponseWriter, *dns.Msg) {
	return func(writer dns.ResponseWriter, request *dns.Msg) {
		response := new(dns.Msg)
		response.SetReply(request)
		response.Authoritative = true

		for _, question := range request.Question {
			name := strings.ToLower(dns.Fqdn(question.Name))
			if !dns.IsSubDomain(Zone, name) {
				response.Rcode = dns.RcodeNameError

				break
			}

			switch question.Qtype {
			case dns.TypeA:
				record, err := dns.NewRR(fmt.Sprintf("%s 30 IN A %s", name, hostIP))
				if err != nil {
					response.Rcode = dns.RcodeServerFailure

					break
				}

				response.Answer = append(response.Answer, record)
			case dns.TypeAAAA:
			default:
			}
		}

		_ = writer.WriteMsg(response)
	}
}

func serveQUIC(ctx context.Context, listener *quic.Listener) error {
	var group sync.WaitGroup
	defer group.Wait()

	for {
		connection, err := listener.Accept(ctx)
		if errors.Is(err, quic.ErrServerClosed) || errors.Is(err, context.Canceled) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("accept QUIC connection: %w", err)
		}

		group.Go(func() {
			serveQUICConnection(ctx, connection)
		})
	}
}

func serveQUICConnection(ctx context.Context, connection *quic.Conn) {
	stream, err := connection.AcceptStream(ctx)
	if err != nil {
		return
	}
	defer func() {
		_ = stream.Close()
	}()

	payload, err := io.ReadAll(io.LimitReader(stream, 4097))
	if err != nil || len(payload) > 4096 {
		return
	}

	_, _ = stream.Write(payload)
}

func listenTCP(ctx context.Context, hostIP string) (net.Listener, error) {
	return listenTCPPort(ctx, hostIP, "0")
}

func listenTCPPort(ctx context.Context, hostIP, port string) (net.Listener, error) {
	listenConfig := net.ListenConfig{}
	requestedAddress := net.JoinHostPort(hostIP, port)
	portNumber, portErr := strconv.Atoi(port)
	privilegedPort := portErr == nil && portNumber > 0 && portNumber < 1024
	listenAddress := requestedAddress

	if runtime.GOOS == "darwin" && privilegedPort {
		listenAddress = net.JoinHostPort("0.0.0.0", port)
	}

	listener, err := listenConfig.Listen(ctx, "tcp4", listenAddress)
	if err != nil {
		if runtime.GOOS == "linux" && privilegedPort && errors.Is(err, syscall.EACCES) {
			return nil, fmt.Errorf(
				"listen on physical host address %s: %w "+
					"(Linux requires net.ipv4.ip_unprivileged_port_start=%s or lower, "+
					"for example sudo sysctl -w net.ipv4.ip_unprivileged_port_start=%s)",
				requestedAddress,
				err,
				port,
				port,
			)
		}

		return nil, fmt.Errorf("listen on physical host address %s: %w", requestedAddress, err)
	}

	if runtime.GOOS == "darwin" && privilegedPort {
		restricted, restrictErr := newPhysicalIPListener(listener, net.ParseIP(hostIP))
		if restrictErr != nil {
			_ = listener.Close()

			return nil, restrictErr
		}

		return restricted, nil
	}

	return listener, nil
}

func newPhysicalIPListener(listener net.Listener, allowedIP net.IP) (*physicalIPListener, error) {
	boundAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return nil, fmt.Errorf("restrict physical host listener with address type %T", listener.Addr())
	}

	allowedIPv4 := allowedIP.To4()
	if allowedIPv4 == nil || allowedIPv4.IsUnspecified() {
		return nil, fmt.Errorf("restrict physical host listener to invalid IPv4 address %q", allowedIP)
	}

	return &physicalIPListener{
		listener: listener,
		address: &net.TCPAddr{
			IP:   slices.Clone(allowedIPv4),
			Port: boundAddress.Port,
			Zone: "",
		},
		allowedIP: slices.Clone(allowedIPv4),
	}, nil
}

func (listener *physicalIPListener) Accept() (net.Conn, error) {
	for {
		connection, err := listener.listener.Accept()
		if err != nil {
			return nil, fmt.Errorf("accept physical host connection: %w", err)
		}

		localAddress, ok := connection.LocalAddr().(*net.TCPAddr)
		if ok && localAddress.IP.Equal(listener.allowedIP) {
			return connection, nil
		}

		_ = connection.Close()
	}
}

func (listener *physicalIPListener) Close() error {
	if err := listener.listener.Close(); err != nil {
		return fmt.Errorf("close physical host listener: %w", err)
	}

	return nil
}

func (listener *physicalIPListener) Addr() net.Addr {
	return listener.address
}

func generateCertificate(hostIP net.IP) (tls.Certificate, []byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate test CA key: %w", err)
	}

	now := time.Now()
	//nolint:exhaustruct_v5 // Certificate templates intentionally set only issuance fields.
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		//nolint:exhaustruct_v5 // The fixture needs only a common name.
		Subject: pkix.Name{
			CommonName: "sbxr e2e test CA",
		},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("create test CA: %w", err)
	}

	caCertificate, err := x509.ParseCertificate(caDER)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("parse test CA: %w", err)
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate test server key: %w", err)
	}

	//nolint:exhaustruct_v5 // Certificate templates intentionally set only issuance fields.
	leafTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		//nolint:exhaustruct_v5 // The fixture needs only a common name.
		Subject: pkix.Name{
			CommonName: strings.TrimSuffix(HTTPSName, "."),
		},
		DNSNames: []string{
			strings.TrimSuffix(HTTPSName, "."),
			strings.TrimSuffix(DoHName, "."),
			strings.TrimSuffix(DoTName, "."),
			strings.TrimSuffix(QUICName, "."),
			"*." + strings.TrimSuffix(Zone, "."),
		},
		IPAddresses: []net.IP{hostIP},
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCertificate, &leafKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("create test server certificate: %w", err)
	}

	leafKeyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("marshal test server key: %w", err)
	}

	certificate, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: nil, Bytes: leafKeyDER}),
	)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("load test server key pair: %w", err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: caDER})

	return certificate, caPEM, nil
}

func (service *httpService) close(ctx context.Context) error {
	shutdownErr := service.server.Shutdown(ctx)
	serveErr := <-service.done

	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("serve HTTP fixture: %w", serveErr))
	}

	return shutdownErr
}

func (service *dnsService) close(ctx context.Context) error {
	shutdownErr := service.server.ShutdownContext(ctx)

	serveErr := <-service.done
	if serveErr != nil {
		shutdownErr = errors.Join(shutdownErr, fmt.Errorf("serve DNS fixture: %w", serveErr))
	}

	return shutdownErr
}

func (service *quicService) close(ctx context.Context) error {
	service.cancel()

	closeErr := service.listener.Close()

	select {
	case serveErr := <-service.done:
		if serveErr != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("serve QUIC fixture: %w", serveErr))
		}
	case <-ctx.Done():
		closeErr = errors.Join(closeErr, fmt.Errorf("wait for QUIC fixture: %w", ctx.Err()))
	}

	return closeErr
}

// Port returns the numeric port in address.
func Port(address string) (int, error) {
	_, value, err := net.SplitHostPort(address)
	if err != nil {
		return 0, fmt.Errorf("split address %q: %w", address, err)
	}

	port, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("parse port in %q: %w", address, err)
	}

	return port, nil
}
