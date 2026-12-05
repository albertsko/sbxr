package flows

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/host/egress/classify"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
)

const (
	maxClassificationBytes = 16 << 10
	defaultClassifyTimeout = 5 * time.Second
	defaultDialTimeout     = 30 * time.Second
	defaultUDPIdleTimeout  = 2 * time.Minute
	maxDatagramSize        = 65535
)

const (
	nameSourceNone = "none"
	nameSourceSNI  = "sni"
	nameSourceHost = "host"
	nameSourceDNS  = "dns"
)

const (
	// ReasonCredentialHTTPS means a credential origin was requested over plaintext HTTP.
	// #nosec G101 -- This is an audit reason code, not a credential.
	ReasonCredentialHTTPS = "credential_https_required"
	// ReasonCredentialECH means ECH hid the credential origin's usable TLS identity.
	// #nosec G101 -- This is an audit reason code, not a credential.
	ReasonCredentialECH = "credential_ech"
	// ReasonCredentialUnbound means the visible credential origin was not resolver-bound.
	// #nosec G101 -- This is an audit reason code, not a credential.
	ReasonCredentialUnbound = "credential_unbound"
	// ReasonCredentialTLS means a credential origin did not meet the TLS interception profile.
	// #nosec G101 -- This is an audit reason code, not a credential.
	ReasonCredentialTLS = "credential_tls_required"
)

// Dialer opens physical-host network connections.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Event describes one flow decision without request data.
type Event struct {
	Proto      string
	Dst        netip.AddrPort
	Name       string
	NameSource string
	Decision   policy.Decision
}

// InterceptFlow identifies one policy-admitted credential TLS connection.
type InterceptFlow struct {
	SNI              string
	Destination      netip.AddrPort
	PolicyGeneration uint64
	RuleGeneration   uint64
}

// Options configures a Handler.
type Options struct {
	Host                  string
	Dialer                Dialer
	Policy                *policy.Policy
	Bound                 func(name string, addr netip.Addr) bool
	NamesFor              func(addr netip.Addr) []string
	OnDecision            func(Event)
	CredentialMatch       func(name string) (generation uint64, ok bool)
	Intercept             func(context.Context, net.Conn, InterceptFlow) error
	ClassificationTimeout time.Duration
	DialTimeout           time.Duration
	UDPIdleTimeout        time.Duration
}

// Handler enforces one host VM's live egress policy.
type Handler struct {
	host            string
	dialer          Dialer
	bound           func(name string, addr netip.Addr) bool
	namesFor        func(addr netip.Addr) []string
	onDecision      func(Event)
	credentialMatch func(string) (uint64, bool)
	intercept       func(context.Context, net.Conn, InterceptFlow) error

	classificationTimeout time.Duration
	dialTimeout           time.Duration
	udpIdleTimeout        time.Duration

	policy atomic.Pointer[policy.Policy]

	mu   sync.Mutex
	open map[*openFlow]struct{}
}

// New returns a flow handler with a closed-by-default policy gate.
func New(opts Options) (*Handler, error) {
	if opts.Host == "" {
		return nil, errors.New("flow handler host is empty")
	}

	if opts.Dialer == nil {
		return nil, errors.New("flow handler dialer is nil")
	}

	if opts.Policy == nil {
		return nil, errors.New("flow handler policy is nil")
	}

	if opts.Bound == nil {
		return nil, errors.New("flow handler bound-name function is nil")
	}

	if opts.NamesFor == nil {
		return nil, errors.New("flow handler address-name function is nil")
	}

	if opts.ClassificationTimeout == 0 {
		opts.ClassificationTimeout = defaultClassifyTimeout
	}

	if opts.ClassificationTimeout < 0 {
		return nil, errors.New("flow classification timeout must be positive")
	}

	if opts.DialTimeout == 0 {
		opts.DialTimeout = defaultDialTimeout
	}

	if opts.DialTimeout < 0 {
		return nil, errors.New("flow dial timeout must be positive")
	}

	if opts.UDPIdleTimeout == 0 {
		opts.UDPIdleTimeout = defaultUDPIdleTimeout
	}

	if opts.UDPIdleTimeout < 0 {
		return nil, errors.New("flow UDP idle timeout must be positive")
	}

	onDecision := opts.OnDecision
	if onDecision == nil {
		onDecision = func(Event) {}
	}

	credentialMatch := opts.CredentialMatch
	if credentialMatch == nil {
		credentialMatch = func(string) (uint64, bool) {
			return 0, false
		}
	}

	intercept := opts.Intercept
	if intercept == nil {
		intercept = func(context.Context, net.Conn, InterceptFlow) error {
			return errors.New("credential interception is unavailable")
		}
	}

	handler := &Handler{
		host:                  opts.Host,
		dialer:                opts.Dialer,
		bound:                 opts.Bound,
		namesFor:              opts.NamesFor,
		onDecision:            onDecision,
		credentialMatch:       credentialMatch,
		intercept:             intercept,
		classificationTimeout: opts.ClassificationTimeout,
		dialTimeout:           opts.DialTimeout,
		udpIdleTimeout:        opts.UDPIdleTimeout,
		policy:                atomic.Pointer[policy.Policy]{},
		mu:                    sync.Mutex{},
		open:                  make(map[*openFlow]struct{}),
	}
	handler.policy.Store(opts.Policy)

	return handler, nil
}

// UpdatePolicy atomically applies next and resets open flows that it denies.
func (h *Handler) UpdatePolicy(next *policy.Policy) {
	if next == nil {
		return
	}

	h.mu.Lock()
	h.policy.Store(next)

	open := make([]*openFlow, 0, len(h.open))
	for flow := range h.open {
		open = append(open, flow)
	}
	h.mu.Unlock()

	for _, flow := range open {
		snapshot, _ := flow.snapshot()

		decision := next.Flow(snapshot)
		if decision.Verdict == policy.VerdictDeny {
			flow.deny(decision)
		}
	}
}

// RevokeNames closes open TCP flows associated with any exact canonical name.
func (h *Handler) RevokeNames(names []string) {
	targets := make(map[string]struct{}, len(names))
	for _, name := range names {
		targets[strings.ToLower(strings.TrimSuffix(name, "."))] = struct{}{}
	}

	h.mu.Lock()

	open := make([]*openFlow, 0, len(h.open))
	for flow := range h.open {
		open = append(open, flow)
	}
	h.mu.Unlock()

	for _, flow := range open {
		snapshot, name := flow.snapshot()
		if _, ok := targets[strings.ToLower(strings.TrimSuffix(name, "."))]; ok {
			flow.abort()
			continue
		}

		for _, candidate := range snapshot.Names {
			if _, ok := targets[strings.ToLower(strings.TrimSuffix(candidate, "."))]; ok {
				flow.abort()
				break
			}
		}
	}
}

// Name evaluates a resolver name against the current policy.
func (h *Handler) Name(name string) policy.Decision {
	return h.policy.Load().Name(name)
}

// Addr evaluates a resolver answer address against the current policy.
func (h *Handler) Addr(addr netip.Addr) policy.Decision {
	return h.policy.Load().Addr(netip.AddrPortFrom(addr.Unmap(), 0))
}

// HandleTCP classifies and relays one guest TCP flow.
func (h *Handler) HandleTCP(
	ctx context.Context,
	guest net.Conn,
	dst netip.AddrPort,
	resetGuest func(),
) error {
	if err := validateFlow(dst, resetGuest); err != nil {
		return err
	}

	classified, err := h.classifyTCP(guest, dst)
	if err != nil {
		return err
	}

	flow := policy.Flow{
		Proto:      policy.ProtoTCP,
		Dst:        dst,
		Names:      classified.names,
		NameSource: classified.source,
	}

	decision, open, dialCtx := h.admit(
		ctx,
		flow,
		classified.name,
		classified.source,
		resetGuest,
	)
	if decision.Verdict == policy.VerdictDeny {
		if classified.http {
			return h.forbidHTTP(guest, dst, classified, decision)
		}

		resetGuest()

		return nil
	}

	defer h.untrack(open)

	ruleGeneration, targeted := h.credentialMatch(classified.name)
	if targeted {
		if reason := credentialFlowReason(classified, dst); reason != "" {
			credentialDecision := policy.Decision{
				Verdict:    policy.VerdictDeny,
				Reason:     credentialReason(reason),
				Rule:       "",
				Generation: decision.Generation,
			}
			h.emit(policy.ProtoTCP.String(), dst, classified.name, classified.source, credentialDecision)

			if classified.http {
				return h.forbidHTTP(guest, dst, classified, credentialDecision)
			}

			resetGuest()

			return nil
		}

		replayed := &replayConn{
			Conn:   guest,
			reader: io.MultiReader(bytes.NewReader(classified.buffered), guest),
		}

		return h.intercept(dialCtx, replayed, InterceptFlow{
			SNI:              classified.name,
			Destination:      dst,
			PolicyGeneration: decision.Generation,
			RuleGeneration:   ruleGeneration,
		})
	}

	host, err := h.dial(dialCtx, "tcp", dst)
	if err != nil {
		if open.deniedState() {
			return nil
		}

		resetGuest()

		return err
	}

	if !open.attach(host) {
		return nil
	}

	if classified.http {
		return h.relayHTTP(ctx, guest, host, dst, classified.buffered, open, true)
	}

	if err := writeFull(host, classified.buffered); err != nil {
		return fmt.Errorf("replay classified TCP bytes to %s: %w", dst, err)
	}

	relayStreams(ctx, guest, host)

	return nil
}

// HandleUDP authorizes and relays one guest UDP flow.
func (h *Handler) HandleUDP(
	ctx context.Context,
	guest net.Conn,
	dst netip.AddrPort,
	resetGuest func(),
) error {
	if err := validateFlow(dst, resetGuest); err != nil {
		return err
	}

	names := h.namesFor(dst.Addr())
	source := nameSourceNone
	name := ""

	if len(names) != 0 {
		source = nameSourceDNS

		if len(names) == 1 {
			name = names[0]
		}
	}

	flow := policy.Flow{
		Proto:      policy.ProtoUDP,
		Dst:        dst,
		Names:      names,
		NameSource: source,
	}

	decision, open, dialCtx := h.admit(ctx, flow, name, source, resetGuest)
	if decision.Verdict == policy.VerdictDeny {
		h.dropUDP(guest)

		return nil
	}

	defer h.untrack(open)

	host, err := h.dial(dialCtx, "udp", dst)
	if err != nil {
		if open.deniedState() {
			return nil
		}

		resetGuest()

		return err
	}

	if !open.attach(host) {
		return nil
	}

	relayDatagrams(ctx, guest, host, h.udpIdleTimeout)

	return nil
}

func validateFlow(dst netip.AddrPort, resetGuest func()) error {
	if !dst.IsValid() || dst.Port() == 0 {
		return fmt.Errorf("flow destination %s is invalid", dst)
	}

	if resetGuest == nil {
		return errors.New("flow reset function is nil")
	}

	return nil
}

type classification struct {
	buffered []byte
	names    []string
	name     string
	source   string
	http     bool
	ech      bool
}

func (h *Handler) classifyTCP(conn net.Conn, dst netip.AddrPort) (classification, error) {
	deadline := time.Now().Add(h.classificationTimeout)
	if err := conn.SetReadDeadline(deadline); err != nil {
		return classification{}, fmt.Errorf("set TCP classification deadline: %w", err)
	}
	defer func() {
		_ = conn.SetReadDeadline(time.Time{})
	}()

	buffered := make([]byte, 0, maxClassificationBytes)
	scratch := make([]byte, 4096)

	for len(buffered) < maxClassificationBytes {
		remaining := maxClassificationBytes - len(buffered)

		n, err := conn.Read(scratch[:min(len(scratch), remaining)])
		if n > 0 {
			buffered = append(buffered, scratch[:n]...)
			if result, complete := h.classifyBytes(buffered, dst); complete {
				result.buffered = buffered
				return result, nil
			}
		}

		if err == nil {
			continue
		}

		if errors.Is(err, io.EOF) {
			break
		}

		if networkErr, ok := errors.AsType[net.Error](err); ok && networkErr.Timeout() {
			break
		}

		return classification{}, fmt.Errorf("read TCP classification bytes: %w", err)
	}

	result := h.classifyFallback(dst)
	result.buffered = buffered

	return result, nil
}

func (h *Handler) classifyBytes(buffered []byte, dst netip.AddrPort) (classification, bool) {
	name, ech, tlsErr := classify.ClientHelloSNI(buffered)
	if tlsErr == nil {
		result := h.classifyVisible(name, nameSourceSNI, false, dst)
		result.ech = ech

		return result, true
	}

	name, httpErr := classify.HTTPHost(buffered)
	if httpErr == nil {
		return h.classifyVisible(name, nameSourceHost, true, dst), true
	}

	incomplete := errors.Is(tlsErr, classify.ErrIncomplete) ||
		errors.Is(httpErr, classify.ErrIncomplete)

	return classification{}, !incomplete
}

func (h *Handler) classifyVisible(
	name string,
	source string,
	http bool,
	dst netip.AddrPort,
) classification {
	result := classification{
		buffered: nil,
		names:    nil,
		name:     name,
		source:   source,
		http:     http,
		ech:      false,
	}
	if name == "" {
		fallback := h.classifyFallback(dst)
		fallback.http = http

		return fallback
	}

	if h.bound(name, dst.Addr()) {
		result.names = []string{name}
	}

	return result
}

func (h *Handler) classifyFallback(dst netip.AddrPort) classification {
	names := h.namesFor(dst.Addr())

	result := classification{
		buffered: nil,
		names:    names,
		name:     "",
		source:   nameSourceNone,
		http:     false,
		ech:      false,
	}
	if len(names) == 0 {
		return result
	}

	result.source = nameSourceDNS
	if len(names) == 1 {
		result.name = names[0]
	}

	return result
}

func credentialFlowReason(classified classification, dst netip.AddrPort) string {
	switch {
	case classified.http:
		return ReasonCredentialHTTPS
	case classified.source != nameSourceSNI || dst.Port() != 443:
		return ReasonCredentialTLS
	case classified.ech:
		return ReasonCredentialECH
	case len(classified.names) != 1:
		return ReasonCredentialUnbound
	default:
		return ""
	}
}

func credentialReason(reason string) policy.Reason {
	switch reason {
	case ReasonCredentialHTTPS:
		return policy.ReasonCredentialHTTPS
	case ReasonCredentialECH:
		return policy.ReasonCredentialECH
	case ReasonCredentialUnbound:
		return policy.ReasonCredentialUnbound
	default:
		return policy.ReasonCredentialTLS
	}
}

type replayConn struct {
	net.Conn
	reader io.Reader
}

func (conn *replayConn) Read(buffer []byte) (int, error) {
	//nolint:wrapcheck // Preserve the io.Reader contract and exact sentinel errors such as io.EOF.
	return conn.reader.Read(buffer)
}

func (h *Handler) relayHTTP(
	ctx context.Context,
	guest net.Conn,
	host net.Conn,
	dst netip.AddrPort,
	initial []byte,
	open *openFlow,
	firstAllowed bool,
) error {
	reader := bufio.NewReaderSize(
		io.MultiReader(bytes.NewReader(initial), guest),
		maxClassificationBytes+1,
	)

	hostDone := make(chan struct{}, 1)
	go copyStream(guest, host, hostDone)

	var waitOnce sync.Once

	wait := func() {
		waitOnce.Do(func() {
			waitForCopy(ctx, guest, host, hostDone)
		})
	}

	defer func() {
		_ = guest.Close()
		_ = host.Close()

		wait()
	}()

	for {
		header, done, err := nextHTTPHeader(reader, open)
		if err != nil {
			return err
		}

		if done {
			_ = closeWrite(host)

			wait()

			return nil
		}

		if firstAllowed {
			firstAllowed = false

			stop, err := forwardHTTPRequest(host, header, reader)
			if err := relayError(open, err); err != nil {
				return err
			}

			if stop {
				wait()

				return nil
			}

			continue
		}

		stop, err := h.relayHTTPRequest(guest, host, dst, header, reader, open)
		if err := relayError(open, err); err != nil {
			return err
		}

		if stop {
			wait()

			return nil
		}
	}
}

func nextHTTPHeader(
	reader *bufio.Reader,
	open *openFlow,
) ([]byte, bool, error) {
	header, err := readHTTPHeader(reader)
	if errors.Is(err, io.EOF) {
		return nil, true, nil
	}

	if err != nil {
		done, flowErr := relayDone(
			open,
			fmt.Errorf("read HTTP request header: %w", err),
		)

		return nil, done, flowErr
	}

	return header, false, nil
}

func relayError(open *openFlow, err error) error {
	if err == nil || open.deniedState() {
		return nil
	}

	return err
}

func relayDone(open *openFlow, err error) (bool, error) {
	err = relayError(open, err)

	return err == nil, err
}

func (h *Handler) relayHTTPRequest(
	guest net.Conn,
	host net.Conn,
	dst netip.AddrPort,
	header []byte,
	reader *bufio.Reader,
	open *openFlow,
) (bool, error) {
	name, err := classify.HTTPHost(header)
	if err != nil {
		return h.relayUnclassifiedHTTP(host, dst, header, reader, open)
	}

	classified := h.classifyVisible(name, nameSourceHost, true, dst)
	flow := policy.Flow{
		Proto:      policy.ProtoTCP,
		Dst:        dst,
		Names:      classified.names,
		NameSource: classified.source,
	}

	decision, active := h.gateOpen(open, flow, classified.name, classified.source)
	if !active {
		return true, nil
	}

	if decision.Verdict == policy.VerdictDeny {
		err := h.forbidHTTP(guest, dst, classified, decision)
		_ = host.Close()

		return true, err
	}

	return forwardHTTPRequest(host, header, reader)
}

func forwardHTTPRequest(
	host net.Conn,
	header []byte,
	reader *bufio.Reader,
) (bool, error) {
	request, err := parseHTTPRequestHeader(header)
	if err != nil {
		return false, fmt.Errorf("parse classified HTTP request: %w", err)
	}

	if err := writeFull(host, header); err != nil {
		return false, fmt.Errorf("forward HTTP request header: %w", err)
	}

	if err := copyRequestBody(host, reader, request); err != nil {
		return false, fmt.Errorf("forward HTTP request body: %w", err)
	}

	if request.Close {
		_ = closeWrite(host)

		return true, nil
	}

	if request.Method != http.MethodConnect &&
		(request.Header.Get("Upgrade") == "" ||
			!headerHasToken(request.Header.Get("Connection"), "upgrade")) {
		return false, nil
	}

	_, _ = io.Copy(host, reader)
	_ = closeWrite(host)

	return true, nil
}

func (h *Handler) relayUnclassifiedHTTP(
	host net.Conn,
	dst netip.AddrPort,
	header []byte,
	reader io.Reader,
	open *openFlow,
) (bool, error) {
	flow := policy.Flow{
		Proto:      policy.ProtoTCP,
		Dst:        dst,
		Names:      nil,
		NameSource: nameSourceNone,
	}

	decision, active := h.gateOpen(open, flow, "", nameSourceNone)
	if !active {
		return true, nil
	}

	if decision.Verdict == policy.VerdictDeny {
		open.abort()

		return true, nil
	}

	if err := writeFull(host, header); err != nil {
		return false, fmt.Errorf("forward unclassified HTTP bytes: %w", err)
	}

	_, _ = io.Copy(host, reader)
	_ = closeWrite(host)

	return true, nil
}

func readHTTPHeader(reader *bufio.Reader) ([]byte, error) {
	header := make([]byte, 0, 1024)

	for {
		line, err := reader.ReadSlice('\n')
		if len(header)+len(line) > maxClassificationBytes {
			return nil, errors.New("HTTP request header exceeds 16 KiB")
		}

		header = append(header, line...)
		if bytes.Equal(line, []byte("\r\n")) {
			return header, nil
		}

		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, errors.New("HTTP request header line exceeds 16 KiB")
			}

			if errors.Is(err, io.EOF) && len(header) == 0 {
				return nil, io.EOF
			}

			return nil, fmt.Errorf("read HTTP request header line: %w", err)
		}
	}
}

func parseHTTPRequestHeader(header []byte) (*http.Request, error) {
	request, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(header)))
	if err != nil {
		return nil, fmt.Errorf("parse HTTP request: %w", err)
	}

	return request, nil
}

func copyRequestBody(destination io.Writer, source *bufio.Reader, request *http.Request) error {
	if len(request.TransferEncoding) != 0 &&
		strings.EqualFold(request.TransferEncoding[len(request.TransferEncoding)-1], "chunked") {
		return copyChunked(destination, source)
	}

	if request.ContentLength <= 0 {
		return nil
	}

	_, err := io.CopyN(destination, source, request.ContentLength)
	if err != nil {
		return fmt.Errorf("copy fixed-length HTTP request body: %w", err)
	}

	return nil
}

func copyChunked(destination io.Writer, source *bufio.Reader) error {
	for {
		line, size, err := readChunkSize(source)
		if err != nil {
			return err
		}

		if err := writeFull(destination, line); err != nil {
			return err
		}

		if size == 0 {
			return copyChunkTrailers(destination, source)
		}

		if size > math.MaxInt64-2 {
			return errors.New("HTTP chunk size exceeds int64")
		}

		if _, err := io.CopyN(destination, source, int64(size)+2); err != nil {
			return fmt.Errorf("copy HTTP request chunk: %w", err)
		}
	}
}

func readChunkSize(source *bufio.Reader) ([]byte, uint64, error) {
	line, err := source.ReadSlice('\n')
	if err != nil {
		return nil, 0, fmt.Errorf("read HTTP chunk size: %w", err)
	}

	if len(line) > maxClassificationBytes {
		return nil, 0, errors.New("HTTP chunk size line exceeds 16 KiB")
	}

	sizeText := strings.TrimSpace(string(line))
	if before, _, ok := strings.Cut(sizeText, ";"); ok {
		sizeText = before
	}

	size, err := strconv.ParseUint(sizeText, 16, 64)
	if err != nil {
		return nil, 0, fmt.Errorf("parse HTTP chunk size %q: %w", sizeText, err)
	}

	return line, size, nil
}

func copyChunkTrailers(destination io.Writer, source *bufio.Reader) error {
	trailerBytes := 0

	for {
		trailer, err := source.ReadSlice('\n')
		if err != nil {
			return fmt.Errorf("read HTTP chunk trailer: %w", err)
		}

		trailerBytes += len(trailer)
		if trailerBytes > maxClassificationBytes {
			return errors.New("HTTP chunk trailers exceed 16 KiB")
		}

		if err := writeFull(destination, trailer); err != nil {
			return err
		}

		if bytes.Equal(trailer, []byte("\r\n")) {
			return nil
		}
	}
}

func headerHasToken(value, token string) bool {
	for part := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}

	return false
}

func closeWrite(conn net.Conn) error {
	if writer, ok := conn.(interface{ CloseWrite() error }); ok {
		if err := writer.CloseWrite(); err != nil {
			return fmt.Errorf("close connection writer: %w", err)
		}

		return nil
	}

	if err := conn.Close(); err != nil {
		return fmt.Errorf("close connection: %w", err)
	}

	return nil
}

func waitForCopy(ctx context.Context, guest, host net.Conn, done <-chan struct{}) {
	select {
	case <-done:
	case <-ctx.Done():
		_ = guest.Close()
		_ = host.Close()

		<-done
	}
}

func (h *Handler) dial(ctx context.Context, proto string, dst netip.AddrPort) (net.Conn, error) {
	network := proto + "6"
	if dst.Addr().Is4() {
		network = proto + "4"
	}

	dialCtx, cancel := context.WithTimeout(ctx, h.dialTimeout)
	defer cancel()

	address := net.JoinHostPort(dst.Addr().String(), strconv.Itoa(int(dst.Port())))

	conn, err := h.dialer.DialContext(dialCtx, network, address)
	if err != nil {
		return nil, fmt.Errorf("dial allowed %s flow to %s: %w", proto, dst, err)
	}

	return conn, nil
}

func (h *Handler) forbidHTTP(
	guest net.Conn,
	dst netip.AddrPort,
	classified classification,
	decision policy.Decision,
) error {
	rule := dst.Addr().String()
	if len(classified.names) == 1 {
		rule = classified.names[0]
	}

	body := fmt.Sprintf(
		"sbxr blocked egress from host %s to %s: %s\nAllow it with: sbxr egress allow %s --host %s\n",
		h.host,
		dst,
		decision.Reason.String(),
		rule,
		h.host,
	)
	if isCredentialReason(decision.Reason.String()) {
		body = fmt.Sprintf(
			"sbxr denied credential request from host %s to %s: %s\n"+
				"Fix the credential or request protocol; an egress allow rule cannot bypass this check.\n",
			h.host,
			dst,
			decision.Reason.String(),
		)
	}

	response := fmt.Sprintf(
		"HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain; charset=utf-8\r\n"+
			"Content-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(body),
		body,
	)
	if err := writeFull(guest, []byte(response)); err != nil {
		return fmt.Errorf("write HTTP egress denial: %w", err)
	}

	if writer, ok := guest.(interface{ CloseWrite() error }); ok {
		_ = writer.CloseWrite()
	}

	return nil
}

func isCredentialReason(reason string) bool {
	switch reason {
	case ReasonCredentialHTTPS,
		ReasonCredentialECH,
		ReasonCredentialUnbound,
		ReasonCredentialTLS:
		return true
	default:
		return false
	}
}

func (h *Handler) dropUDP(guest net.Conn) {
	if err := guest.SetReadDeadline(time.Now().Add(h.udpIdleTimeout)); err != nil {
		return
	}

	buffer := make([]byte, maxDatagramSize)
	for {
		if _, err := guest.Read(buffer); err != nil {
			return
		}
	}
}

func (h *Handler) admit(
	ctx context.Context,
	flow policy.Flow,
	name string,
	source string,
	resetGuest func(),
) (policy.Decision, *openFlow, context.Context) {
	h.mu.Lock()
	defer h.mu.Unlock()

	decision := h.policy.Load().Flow(flow)
	h.emit(flow.Proto.String(), flow.Dst, name, source, decision)

	if decision.Verdict == policy.VerdictDeny {
		return decision, nil, ctx
	}

	dialCtx, cancel := context.WithCancel(ctx)
	open := &openFlow{
		mu:         sync.Mutex{},
		flow:       flow,
		name:       name,
		source:     source,
		host:       nil,
		cancel:     cancel,
		resetGuest: resetGuest,
		onDeny: func(flow policy.Flow, name, source string, decision policy.Decision) {
			h.emit(flow.Proto.String(), flow.Dst, name, source, decision)
		},
		denied: false,
		once:   sync.Once{},
	}
	h.open[open] = struct{}{}

	return decision, open, dialCtx
}

func (h *Handler) gateOpen(
	open *openFlow,
	flow policy.Flow,
	name string,
	source string,
) (policy.Decision, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if !open.set(flow, name, source) {
		return policy.Decision{}, false
	}

	decision := h.policy.Load().Flow(flow)
	h.emit(flow.Proto.String(), flow.Dst, name, source, decision)

	return decision, true
}

func (h *Handler) untrack(flow *openFlow) {
	h.mu.Lock()
	delete(h.open, flow)
	h.mu.Unlock()

	flow.close()
}

func (h *Handler) emit(
	proto string,
	dst netip.AddrPort,
	name string,
	source string,
	decision policy.Decision,
) {
	if source == "" {
		source = nameSourceNone
	}

	h.onDecision(Event{
		Proto:      proto,
		Dst:        dst,
		Name:       name,
		NameSource: source,
		Decision:   decision,
	})
}

type openFlow struct {
	mu         sync.Mutex
	flow       policy.Flow
	name       string
	source     string
	host       net.Conn
	cancel     context.CancelFunc
	resetGuest func()
	onDeny     func(policy.Flow, string, string, policy.Decision)
	denied     bool
	once       sync.Once
}

func (f *openFlow) set(flow policy.Flow, name, source string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.denied {
		return false
	}

	f.flow = flow
	f.name = name
	f.source = source

	return true
}

func (f *openFlow) snapshot() (policy.Flow, string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.flow, f.name
}

func (f *openFlow) attach(host net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.denied {
		_ = host.Close()

		return false
	}

	f.host = host

	return true
}

func (f *openFlow) deniedState() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.denied
}

func (f *openFlow) close() {
	f.mu.Lock()
	host := f.host
	f.host = nil
	f.cancel()
	f.mu.Unlock()

	if host != nil {
		_ = host.Close()
	}
}

func (f *openFlow) deny(decision policy.Decision) {
	f.once.Do(func() {
		flow, name, source, host := f.stop()

		f.onDeny(flow, name, source, decision)
		f.resetGuest()

		if host != nil {
			_ = host.Close()
		}
	})
}

func (f *openFlow) abort() {
	f.once.Do(func() {
		_, _, _, host := f.stop()
		f.resetGuest()

		if host != nil {
			_ = host.Close()
		}
	})
}

func (f *openFlow) stop() (policy.Flow, string, string, net.Conn) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.denied = true
	host := f.host
	f.host = nil
	f.cancel()

	return f.flow, f.name, f.source, host
}

func relayStreams(ctx context.Context, guest, host net.Conn) {
	done := make(chan struct{}, 2)
	go copyStream(host, guest, done)
	go copyStream(guest, host, done)

	completed := 0
	cancel := ctx.Done()

	for completed != 2 {
		select {
		case <-done:
			completed++
		case <-cancel:
			_ = guest.Close()
			_ = host.Close()
			cancel = nil
		}
	}

	_ = guest.Close()
	_ = host.Close()
}

func copyStream(destination, source net.Conn, done chan<- struct{}) {
	_, _ = io.Copy(destination, source)
	if writer, ok := destination.(interface{ CloseWrite() error }); ok {
		_ = writer.CloseWrite()
	}

	done <- struct{}{}
}

func relayDatagrams(ctx context.Context, guest, host net.Conn, idle time.Duration) {
	resetReadDeadlines(guest, host, idle)

	done := make(chan struct{}, 2)
	go copyDatagrams(host, guest, func() {
		resetReadDeadlines(guest, host, idle)
	}, done)
	go copyDatagrams(guest, host, func() {
		resetReadDeadlines(guest, host, idle)
	}, done)

	completed := 0

	select {
	case <-done:
		completed++
	case <-ctx.Done():
	}

	_ = guest.Close()
	_ = host.Close()

	for completed != 2 {
		<-done

		completed++
	}
}

func copyDatagrams(destination, source net.Conn, activity func(), done chan<- struct{}) {
	defer func() {
		done <- struct{}{}
	}()

	buffer := make([]byte, maxDatagramSize)
	for {
		n, err := source.Read(buffer)
		if err != nil {
			return
		}

		activity()

		written, err := destination.Write(buffer[:n])
		if err != nil || written != n {
			return
		}
	}
}

func resetReadDeadlines(first, second net.Conn, idle time.Duration) {
	deadline := time.Now().Add(idle)
	_ = first.SetReadDeadline(deadline)
	_ = second.SetReadDeadline(deadline)
}

func writeFull(writer io.Writer, data []byte) error {
	for len(data) != 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write data: %w", err)
		}

		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}
