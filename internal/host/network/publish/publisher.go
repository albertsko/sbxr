package publish

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/albertsko/sbxr/internal/proto/api"
	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	defaultAdmissionTimeout = 30 * time.Second
	defaultGuestDialTimeout = 30 * time.Second
	defaultUDPIdleTimeout   = 2 * time.Minute
	defaultMaxUDPSessions   = 1024
	ephemeralAttempts       = 32
	maxDatagramSize         = 65535
	logKeyContainerPort     = "container_port"
	logKeyError             = "error"
	logKeyHostPort          = "host_port"
	logKeyPort              = "port"
	logKeyProtocol          = "protocol"
)

var errTooManyUDPSessions = errors.New("published UDP client limit reached")

// ErrorCode classifies an admission failure for the host API.
type ErrorCode string

const (
	ErrorConflict     ErrorCode = "conflict"
	ErrorPolicyDenied ErrorCode = "policy_denied"
	ErrorInvalid      ErrorCode = "invalid_request"
	ErrorClosed       ErrorCode = "unavailable"
)

// AdmissionError is a Docker-facing port admission failure.
type AdmissionError struct {
	Code ErrorCode
	Text string
	Err  error
}

func (e *AdmissionError) Error() string {
	return e.Text
}

func (e *AdmissionError) Unwrap() error {
	return e.Err
}

// CodeOf returns the stable error code for err.
func CodeOf(err error) ErrorCode {
	if admissionErr, ok := errors.AsType[*AdmissionError](err); ok {
		return admissionErr.Code
	}

	return ErrorInvalid
}

// Options configures a Publisher.
type Options struct {
	// AcquireActivity runs before dispatch. A nil release refuses this relay.
	//exhaustruct:optional
	AcquireActivity  func(string) func()
	Allow            []PortRange
	Deny             []PortRange
	DialGuest        func(ctx context.Context, network string, port uint16) (net.Conn, error)
	Logger           *slog.Logger
	AdmissionTimeout time.Duration
	GuestDialTimeout time.Duration
	UDPIdleTimeout   time.Duration
	MaxUDPSessions   int
}

// Binding describes one committed physical-host loopback binding.
type Binding struct {
	Protocol      guestapi.PortProtocol
	HostPort      uint16
	ContainerPort uint16
	ContainerID   string
	IPv6          bool
}

// Publisher owns loopback listeners and their guest relays.
type Publisher struct {
	acquireActivity  func(string) func()
	dialGuest        func(context.Context, string, uint16) (net.Conn, error)
	logger           *slog.Logger
	admissionTimeout time.Duration
	guestDialTimeout time.Duration
	udpIdleTimeout   time.Duration
	maxUDPSessions   int

	mu         sync.Mutex
	policy     Policy
	pending    map[string]*admission
	containers map[string][]*admission
	closed     bool
}

// New returns a loopback-only publisher.
func New(opts Options) *Publisher {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	if opts.AdmissionTimeout <= 0 {
		opts.AdmissionTimeout = defaultAdmissionTimeout
	}

	if opts.UDPIdleTimeout <= 0 {
		opts.UDPIdleTimeout = defaultUDPIdleTimeout
	}

	if opts.GuestDialTimeout <= 0 {
		opts.GuestDialTimeout = defaultGuestDialTimeout
	}

	if opts.MaxUDPSessions <= 0 {
		opts.MaxUDPSessions = defaultMaxUDPSessions
	}

	acquire := opts.AcquireActivity
	if acquire == nil {
		acquire = func(string) func() { return func() {} }
	}

	return &Publisher{
		acquireActivity:  acquire,
		dialGuest:        opts.DialGuest,
		logger:           logger,
		admissionTimeout: opts.AdmissionTimeout,
		guestDialTimeout: opts.GuestDialTimeout,
		udpIdleTimeout:   opts.UDPIdleTimeout,
		maxUDPSessions:   opts.MaxUDPSessions,
		policy:           NewPolicy(opts.Allow, opts.Deny),
		pending:          make(map[string]*admission),
		containers:       make(map[string][]*admission),
		mu:               sync.Mutex{},
		closed:           false,
	}
}

// Admit binds every requested port atomically and returns the physical host ports.
func (p *Publisher) Admit(
	ctx context.Context,
	requestID string,
	requests []guestapi.PortRequest,
) ([]guestapi.AdmittedPort, error) {
	if ctx == nil {
		return nil, invalidError("context is required")
	}

	if requestID == "" {
		return nil, invalidError("port admission request ID is required")
	}

	if len(requests) == 0 {
		return nil, invalidError("port admission must contain at least one port")
	}

	if p.dialGuest == nil {
		return nil, closedError("published port relay is unavailable")
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, closedError("published port relay is closed")
	}

	if _, exists := p.pending[requestID]; exists {
		p.mu.Unlock()
		return nil, conflictError("port admission request %q already exists", requestID)
	}

	policy := p.policy
	p.mu.Unlock()

	admission := &admission{
		requestID:   requestID,
		containerID: "",
		bindings:    nil,
		timer:       nil,
		closeOnce:   sync.Once{},
	}
	ports := make([]guestapi.AdmittedPort, 0, len(requests))

	for _, request := range requests {
		binding, err := p.bind(ctx, policy, request)
		if err != nil {
			admission.close()
			return nil, err
		}

		admission.bindings = append(admission.bindings, binding)
		ports = append(ports, guestapi.AdmittedPort{
			Protocol:      request.Protocol,
			ContainerPort: request.ContainerPort,
			HostPort:      binding.hostPort,
		})
	}

	for _, binding := range admission.bindings {
		binding.start()
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		admission.close()

		return nil, closedError("published port relay is closed")
	}

	if _, exists := p.pending[requestID]; exists {
		p.mu.Unlock()
		admission.close()

		return nil, conflictError("port admission request %q already exists", requestID)
	}

	p.pending[requestID] = admission
	admission.timer = time.AfterFunc(p.admissionTimeout, func() {
		p.expire(requestID, admission)
	})
	p.mu.Unlock()

	return ports, nil
}

// Commit assigns a pending admission to a container.
func (p *Publisher) Commit(requestID, containerID string) error {
	if requestID == "" {
		return invalidError("port admission request ID is required")
	}

	if containerID == "" {
		return invalidError("container ID is required")
	}

	p.mu.Lock()

	admission, exists := p.pending[requestID]
	if !exists {
		p.mu.Unlock()
		return conflictError("port admission request %q does not exist or expired", requestID)
	}

	delete(p.pending, requestID)

	if admission.timer != nil {
		admission.timer.Stop()
	}

	admission.containerID = containerID
	p.containers[containerID] = append(p.containers[containerID], admission)
	p.mu.Unlock()

	return nil
}

// Abort releases a pending admission. It is idempotent.
func (p *Publisher) Abort(requestID string) {
	p.mu.Lock()
	admission := p.pending[requestID]
	delete(p.pending, requestID)
	p.mu.Unlock()

	if admission != nil {
		admission.close()
	}
}

// Release closes every binding and active relay for a container. It is idempotent.
func (p *Publisher) Release(containerID string) {
	p.mu.Lock()
	admissions := p.containers[containerID]
	delete(p.containers, containerID)
	p.mu.Unlock()

	for _, admission := range admissions {
		admission.close()
	}
}

// Reconcile releases committed admissions for containers that no longer exist.
// Pending admissions are unchanged because ContainerCreate may still be in flight.
func (p *Publisher) Reconcile(containerIDs []string) {
	live := make(map[string]struct{}, len(containerIDs))
	for _, containerID := range containerIDs {
		live[containerID] = struct{}{}
	}

	var removed []*admission

	p.mu.Lock()

	for containerID, admissions := range p.containers {
		if _, ok := live[containerID]; ok {
			continue
		}

		removed = append(removed, admissions...)

		delete(p.containers, containerID)
	}
	p.mu.Unlock()

	for _, admission := range removed {
		admission.close()
	}
}

// Active returns a stable snapshot of committed bindings.
func (p *Publisher) Active() []Binding {
	p.mu.Lock()
	defer p.mu.Unlock()

	var bindings []Binding

	for containerID, admissions := range p.containers {
		for _, admission := range admissions {
			for _, state := range admission.bindings {
				bindings = append(bindings, Binding{
					Protocol:      state.protocol,
					HostPort:      state.hostPort,
					ContainerPort: state.containerPort,
					ContainerID:   containerID,
					IPv6:          state.ipv6,
				})
			}
		}
	}

	slices.SortFunc(bindings, func(a, b Binding) int {
		if result := stringCompare(a.ContainerID, b.ContainerID); result != 0 {
			return result
		}

		if result := stringCompare(string(a.Protocol), string(b.Protocol)); result != 0 {
			return result
		}

		if a.HostPort < b.HostPort {
			return -1
		}

		if a.HostPort > b.HostPort {
			return 1
		}

		return 0
	})

	return bindings
}

func stringCompare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// SetPolicy changes admission policy for future requests. Existing bindings stay active.
func (p *Publisher) SetPolicy(allow, deny []PortRange) {
	p.mu.Lock()
	p.policy = NewPolicy(allow, deny)
	p.mu.Unlock()
}

// Ports returns committed bindings in the daemon status format.
func (p *Publisher) Ports() []api.PublishedPort {
	active := p.Active()
	ports := make([]api.PublishedPort, 0, len(active))

	for _, binding := range active {
		ports = append(ports, api.PublishedPort{
			Protocol:      string(binding.Protocol),
			HostPort:      binding.HostPort,
			ContainerPort: binding.ContainerPort,
			ContainerID:   binding.ContainerID,
			IPv6:          binding.IPv6,
		})
	}

	return ports
}

// Close closes all listeners and active relays.
func (p *Publisher) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}

	p.closed = true
	admissions := make([]*admission, 0, len(p.pending)+len(p.containers))
	admissions = slices.AppendSeq(admissions, maps.Values(p.pending))

	for _, committed := range p.containers {
		admissions = append(admissions, committed...)
	}

	clear(p.pending)
	clear(p.containers)
	p.mu.Unlock()

	for _, admission := range admissions {
		admission.close()
	}

	return nil
}

func (p *Publisher) expire(requestID string, expected *admission) {
	p.mu.Lock()

	admission := p.pending[requestID]
	if admission == expected {
		delete(p.pending, requestID)
	}
	p.mu.Unlock()

	if admission == expected {
		admission.close()
	}
}

func (p *Publisher) bind(
	ctx context.Context,
	policy Policy,
	request guestapi.PortRequest,
) (*bindingState, error) {
	if request.Protocol != guestapi.PortProtocolTCP && request.Protocol != guestapi.PortProtocolUDP {
		return nil, invalidError("protocol %q is unsupported: use tcp or udp", request.Protocol)
	}

	if request.ContainerPort == 0 {
		return nil, invalidError("container port 0 is outside 1-65535")
	}

	if request.RequestedHostPort != 0 {
		if !policy.Allows(request.RequestedHostPort) {
			return nil, deniedError(
				"requested host port %d is denied by sbxr port policy",
				request.RequestedHostPort,
			)
		}

		return p.bindPort(ctx, request, request.RequestedHostPort)
	}

	return p.bindAnyPort(ctx, policy, request)
}

func (p *Publisher) bindAnyPort(
	ctx context.Context,
	policy Policy,
	request guestapi.PortRequest,
) (*bindingState, error) {
	for range ephemeralAttempts {
		binding, err := p.bindPort(ctx, request, 0)
		if err != nil {
			return nil, err
		}

		if policy.Allows(binding.hostPort) {
			return binding, nil
		}

		binding.close()
	}

	for _, allowed := range policy.allow {
		for candidate := int(allowed.first); candidate <= int(allowed.last); candidate++ {
			port := uint16(candidate) // #nosec G115 -- candidate is bounded by a uint16 PortRange.
			if !policy.Allows(port) {
				continue
			}

			binding, err := p.bindPort(ctx, request, port)
			if err == nil {
				return binding, nil
			}
		}
	}

	return nil, deniedError("no host port is available within the sbxr port policy")
}

func (p *Publisher) bindPort(
	ctx context.Context,
	request guestapi.PortRequest,
	port uint16,
) (*bindingState, error) {
	state := newBindingState(p, request)
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))

	var listenConfig net.ListenConfig

	switch request.Protocol {
	case guestapi.PortProtocolTCP:
		listener, err := listenConfig.Listen(ctx, "tcp4", address)
		if err != nil {
			return nil, bindError(address, err)
		}

		state.tcpListeners = append(state.tcpListeners, listener)
		state.hostPort = addressPort(listener.Addr())

		ipv6Address := net.JoinHostPort("::1", strconv.Itoa(int(state.hostPort)))

		ipv6Listener, ipv6Err := listenConfig.Listen(ctx, "tcp6", ipv6Address)
		if ipv6Err == nil {
			state.tcpListeners = append(state.tcpListeners, ipv6Listener)
			state.ipv6 = true
		} else {
			p.logger.Debug(
				"IPv6 published port is unavailable",
				logKeyProtocol,
				"tcp",
				logKeyPort,
				state.hostPort,
				logKeyError,
				ipv6Err,
			)
		}
	case guestapi.PortProtocolUDP:
		packetConn, err := listenConfig.ListenPacket(ctx, "udp4", address)
		if err != nil {
			return nil, bindError(address, err)
		}

		state.udpSockets = append(state.udpSockets, packetConn)
		state.hostPort = addressPort(packetConn.LocalAddr())

		ipv6Address := net.JoinHostPort("::1", strconv.Itoa(int(state.hostPort)))

		ipv6Conn, ipv6Err := listenConfig.ListenPacket(ctx, "udp6", ipv6Address)
		if ipv6Err == nil {
			state.udpSockets = append(state.udpSockets, ipv6Conn)
			state.ipv6 = true
		} else {
			p.logger.Debug(
				"IPv6 published port is unavailable",
				logKeyProtocol,
				"udp",
				logKeyPort,
				state.hostPort,
				logKeyError,
				ipv6Err,
			)
		}
	}

	return state, nil
}

func addressPort(address net.Addr) uint16 {
	_, portText, err := net.SplitHostPort(address.String())
	if err != nil {
		return 0
	}

	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return 0
	}

	return uint16(port)
}

func invalidError(format string, args ...any) error {
	return &AdmissionError{
		Code: ErrorInvalid,
		Text: "driver failed programming external connectivity: " + fmt.Sprintf(format, args...),
		Err:  nil,
	}
}

func conflictError(format string, args ...any) error {
	return &AdmissionError{
		Code: ErrorConflict,
		Text: "driver failed programming external connectivity: " + fmt.Sprintf(format, args...),
		Err:  nil,
	}
}

func deniedError(format string, args ...any) error {
	return &AdmissionError{
		Code: ErrorPolicyDenied,
		Text: "driver failed programming external connectivity: " + fmt.Sprintf(format, args...),
		Err:  nil,
	}
}

func closedError(text string) error {
	return &AdmissionError{
		Code: ErrorClosed,
		Text: "driver failed programming external connectivity: " + text,
		Err:  nil,
	}
}

func bindError(address string, err error) error {
	return &AdmissionError{
		Code: ErrorConflict,
		Text: fmt.Sprintf(
			"driver failed programming external connectivity: Bind for %s failed: port is already allocated: %v",
			address,
			err,
		),
		Err: err,
	}
}

type admission struct {
	requestID   string
	containerID string
	bindings    []*bindingState
	timer       *time.Timer
	closeOnce   sync.Once
}

func (a *admission) close() {
	a.closeOnce.Do(func() {
		if a.timer != nil {
			a.timer.Stop()
		}

		for _, binding := range a.bindings {
			binding.close()
		}
	})
}

type bindingState struct {
	publisher     *Publisher
	protocol      guestapi.PortProtocol
	containerPort uint16
	hostPort      uint16
	ipv6          bool

	ctx    context.Context
	cancel context.CancelFunc

	tcpListeners []net.Listener
	udpSockets   []net.PacketConn

	mu          sync.Mutex
	closing     bool
	tcpRelays   map[*tcpRelay]struct{}
	udpSessions map[udpSessionKey]*udpSession
	wg          sync.WaitGroup
	closeOnce   sync.Once
}

func newBindingState(publisher *Publisher, request guestapi.PortRequest) *bindingState {
	ctx, cancel := context.WithCancel(context.Background())

	return &bindingState{
		publisher:     publisher,
		protocol:      request.Protocol,
		containerPort: request.ContainerPort,
		hostPort:      0,
		ipv6:          false,
		ctx:           ctx,
		cancel:        cancel,
		tcpListeners:  nil,
		udpSockets:    nil,
		mu:            sync.Mutex{},
		closing:       false,
		tcpRelays:     make(map[*tcpRelay]struct{}),
		udpSessions:   make(map[udpSessionKey]*udpSession),
		wg:            sync.WaitGroup{},
		closeOnce:     sync.Once{},
	}
}

func (b *bindingState) start() {
	for _, listener := range b.tcpListeners {
		b.wg.Go(func() {
			b.acceptTCP(listener)
		})
	}

	for index, socket := range b.udpSockets {
		b.wg.Go(func() {
			b.receiveUDP(index, socket)
		})
	}
}

func (b *bindingState) close() {
	b.closeOnce.Do(func() {
		b.cancel()

		b.mu.Lock()
		b.closing = true
		tcpRelays := slices.Collect(maps.Keys(b.tcpRelays))
		udpSessions := slices.Collect(maps.Values(b.udpSessions))
		b.mu.Unlock()

		for _, listener := range b.tcpListeners {
			_ = listener.Close()
		}

		for _, socket := range b.udpSockets {
			_ = socket.Close()
		}

		for _, relay := range tcpRelays {
			relay.close()
		}

		for _, session := range udpSessions {
			session.close()
		}

		b.wg.Wait()
	})
}

type tcpRelay struct {
	host  net.Conn
	guest net.Conn
	once  sync.Once
}

func (r *tcpRelay) close() {
	r.once.Do(func() {
		_ = r.host.Close()
		if r.guest != nil {
			_ = r.guest.Close()
		}
	})
}

type udpSessionKey struct {
	socket int
	client string
}

type udpSession struct {
	writes sync.WaitGroup
	key    udpSessionKey
	socket net.PacketConn
	client net.Addr
	guest  net.Conn
	once   sync.Once
}

func (s *udpSession) close() {
	s.once.Do(func() {
		_ = s.guest.Close()
	})
}
