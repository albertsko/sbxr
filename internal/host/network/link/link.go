package link

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	gvstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

const (
	defaultQueueDepth  = 128
	writeRetryInterval = time.Millisecond
)

var (
	GuestMAC   = mustParseLinkAddress(guestapi.GuestMAC)   // GuestMAC is the fixed guest Ethernet address.
	GatewayMAC = mustParseLinkAddress(guestapi.GatewayMAC) // GatewayMAC is the fixed gateway Ethernet address.
)

var (
	// ErrDescriptorAttached indicates that an endpoint already owns a descriptor.
	ErrDescriptorAttached = errors.New("unixgram descriptor is already attached")
	// ErrNoDescriptor indicates that an endpoint has no descriptor.
	ErrNoDescriptor = errors.New("unixgram descriptor is not attached")
	// ErrEndpointClosed indicates that the endpoint has been permanently closed.
	ErrEndpointClosed = errors.New("link endpoint is closed")
	// ErrInvalidState indicates that the requested state cannot be entered.
	ErrInvalidState = errors.New("invalid link endpoint state")
)

// State controls whether guest frames may enter the network stack.
type State uint8

const (
	StateClosed State = iota // StateClosed drains and drops guest frames and drops stack output.
	StateActive              // StateActive passes frames between the descriptor and the network stack.
)

// Options configures an Endpoint.
type Options struct {
	LinkAddress tcpip.LinkAddress
	QueueDepth  int
}

// DropStats counts frames dropped for each reason.
type DropStats struct {
	Closed    uint64
	QueueFull uint64
	Oversize  uint64
	Malformed uint64
	IO        uint64
	Detached  uint64
}

// Stats is a consistent snapshot of endpoint counters.
type Stats struct {
	ReceivedFrames uint64
	ReceivedBytes  uint64
	SentFrames     uint64
	SentBytes      uint64
	InboundDrops   DropStats
	OutboundDrops  DropStats
}

// Endpoint is a gVisor Ethernet link endpoint backed by a Unix datagram socket.
type Endpoint struct {
	*ethernet.Endpoint
	raw *rawEndpoint
}

var _ gvstack.LinkEndpoint = (*Endpoint)(nil)

func mustParseLinkAddress(value string) tcpip.LinkAddress {
	address, err := net.ParseMAC(value)
	if err != nil {
		panic(fmt.Sprintf("parse fixed link address %q: %v", value, err))
	}

	return tcpip.LinkAddress(address)
}

// New creates a closed endpoint without a descriptor.
func New(opts Options) (*Endpoint, error) {
	if opts.LinkAddress == "" {
		opts.LinkAddress = GatewayMAC
	}

	if len(opts.LinkAddress) != header.EthernetAddressSize {
		return nil, fmt.Errorf("link address length %d, want %d", len(opts.LinkAddress), header.EthernetAddressSize)
	}

	if opts.QueueDepth == 0 {
		opts.QueueDepth = defaultQueueDepth
	}

	if opts.QueueDepth < 0 {
		return nil, fmt.Errorf("queue depth must be positive")
	}

	raw := &rawEndpoint{
		transition:     sync.Mutex{},
		mu:             sync.RWMutex{},
		dispatcher:     nil,
		linkAddress:    opts.LinkAddress,
		queueDepth:     opts.QueueDepth,
		state:          StateClosed,
		attachment:     nil,
		permanentClose: false,
		onClose:        nil,
		closeOnce:      sync.Once{},
		stats:          endpointStats{},
	}

	return &Endpoint{
		Endpoint: ethernet.New(raw),
		raw:      raw,
	}, nil
}

// SetMTU implements stack.LinkEndpoint. The wire MTU is fixed.
func (e *Endpoint) SetMTU(uint32) {
	e.raw.SetMTU(MaxFrameSize)
}

// AttachDescriptor takes ownership of file and starts draining it in StateClosed.
func (e *Endpoint) AttachDescriptor(file *os.File) error {
	return e.raw.attachDescriptor(file)
}

// DetachDescriptor stops descriptor workers and returns an owned descriptor.
//
// The endpoint enters StateClosed before any descriptor is returned.
func (e *Endpoint) DetachDescriptor() (*os.File, error) {
	return e.raw.detachDescriptor()
}

// SetState changes whether frames may enter or leave the network stack.
func (e *Endpoint) SetState(state State) error {
	return e.raw.setState(state)
}

// State returns the current endpoint state.
func (e *Endpoint) State() State {
	return e.raw.currentState()
}

// DescriptorAttached reports whether the endpoint owns a descriptor.
func (e *Endpoint) DescriptorAttached() bool {
	return e.raw.descriptorAttached()
}

// WithActive runs fn while the endpoint remains active.
//
// The return value reports whether fn ran. StateClosed and descriptor detachment
// wait for fn, making this the admission barrier for outbound dials.
func (e *Endpoint) WithActive(fn func()) bool {
	return e.raw.withActive(fn)
}

// Stats returns a snapshot of endpoint counters.
func (e *Endpoint) Stats() Stats {
	return e.raw.stats.snapshot()
}

type attachment struct {
	conn       *net.UnixConn
	stop       chan struct{}
	readDone   chan struct{}
	activation chan chan error
	tx         chan []byte
	rx         chan []byte
	wg         sync.WaitGroup
}

type rawEndpoint struct {
	transition sync.Mutex
	mu         sync.RWMutex

	dispatcher     gvstack.NetworkDispatcher
	linkAddress    tcpip.LinkAddress
	queueDepth     int
	state          State
	attachment     *attachment
	permanentClose bool
	onClose        func()
	closeOnce      sync.Once

	stats endpointStats
}

var _ gvstack.LinkEndpoint = (*rawEndpoint)(nil)

func (e *rawEndpoint) attachDescriptor(file *os.File) error {
	if file == nil {
		return fmt.Errorf("attach unixgram descriptor: nil file")
	}

	conn, err := net.FileConn(file)
	closeErr := file.Close()

	if err != nil {
		return fmt.Errorf("attach unixgram descriptor: %w", err)
	}

	if closeErr != nil {
		_ = conn.Close()
		return fmt.Errorf("close transferred descriptor: %w", closeErr)
	}

	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return fmt.Errorf("attach unixgram descriptor: got %T, want *net.UnixConn", conn)
	}

	a := &attachment{
		conn:       unixConn,
		stop:       make(chan struct{}),
		readDone:   make(chan struct{}),
		activation: make(chan chan error, 1),
		tx:         make(chan []byte, e.queueDepth),
		rx:         make(chan []byte, e.queueDepth),
		wg:         sync.WaitGroup{},
	}

	e.transition.Lock()
	defer e.transition.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.permanentClose {
		_ = unixConn.Close()
		return ErrEndpointClosed
	}

	if e.attachment != nil {
		_ = unixConn.Close()
		return ErrDescriptorAttached
	}

	e.state = StateClosed
	e.attachment = a
	a.wg.Go(func() {
		e.readLoop(a)
	})
	a.wg.Go(func() {
		e.dispatchLoop(a)
	})
	a.wg.Go(func() {
		e.writeLoop(a)
	})

	return nil
}

func (e *rawEndpoint) detachDescriptor() (*os.File, error) {
	e.transition.Lock()
	defer e.transition.Unlock()

	e.mu.Lock()
	if e.attachment == nil {
		e.mu.Unlock()
		return nil, ErrNoDescriptor
	}

	a := e.attachment
	e.state = StateClosed
	e.attachment = nil

	close(a.stop)
	file, fileErr := a.conn.File()
	closeErr := a.conn.Close()
	e.mu.Unlock()

	a.wg.Wait()

	if fileErr != nil {
		return nil, fmt.Errorf("duplicate detached descriptor: %w", fileErr)
	}

	if closeErr != nil {
		_ = file.Close()
		return nil, fmt.Errorf("close endpoint descriptor: %w", closeErr)
	}

	return file, nil
}

func (e *rawEndpoint) setState(state State) error {
	if state != StateClosed && state != StateActive {
		return ErrInvalidState
	}

	e.transition.Lock()
	defer e.transition.Unlock()

	e.mu.Lock()
	if e.permanentClose {
		e.mu.Unlock()
		return ErrEndpointClosed
	}

	a := e.attachment
	if state == StateActive && a == nil {
		e.mu.Unlock()
		return ErrNoDescriptor
	}

	if state == StateClosed {
		e.state = state
		e.mu.Unlock()

		return nil
	}

	if e.state == StateActive {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()

	result := make(chan error, 1)
	a.activation <- result

	if err := a.conn.SetReadDeadline(time.Now()); err != nil {
		return fmt.Errorf("interrupt descriptor read for activation: %w", err)
	}

	select {
	case err := <-result:
		return err
	case <-a.readDone:
		return fmt.Errorf("activate endpoint: descriptor reader stopped")
	}
}

func (e *rawEndpoint) currentState() State {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.state
}

func (e *rawEndpoint) descriptorAttached() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.attachment != nil
}

func (e *rawEndpoint) withActive(fn func()) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	if e.state != StateActive || e.attachment == nil || e.permanentClose {
		return false
	}

	fn()

	return true
}

func (e *rawEndpoint) readLoop(a *attachment) {
	defer close(a.readDone)

	buf := make([]byte, MaxFrameSize+1)
	for {
		n, _, _, _, err := a.conn.ReadMsgUnix(buf, nil)
		if err != nil {
			if stopped(a.stop) {
				return
			}

			if networkErr, ok := errors.AsType[net.Error](err); ok && networkErr.Timeout() {
				select {
				case result := <-a.activation:
					result <- e.drainAndActivate(a, buf)
					continue
				default:
				}
			}

			e.stats.inbound.io.Add(1)

			return
		}

		frame := e.recordInbound(buf[:n])
		if frame == nil {
			continue
		}

		e.mu.RLock()
		active := e.state == StateActive && e.attachment == a && !e.permanentClose
		e.mu.RUnlock()

		if !active {
			e.stats.inbound.closed.Add(1)
			continue
		}

		frameCopy := append([]byte(nil), frame...)
		select {
		case a.rx <- frameCopy:
		case <-a.stop:
			return
		default:
			e.stats.inbound.queueFull.Add(1)
		}
	}
}

func (e *rawEndpoint) drainAndActivate(a *attachment, buf []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.attachment != a || e.permanentClose {
		return ErrNoDescriptor
	}

	for {
		n, _, _, _, err := a.conn.ReadMsgUnix(buf, nil)
		if err != nil {
			if networkErr, ok := errors.AsType[net.Error](err); ok && networkErr.Timeout() {
				break
			}

			return fmt.Errorf("drain descriptor before activation: %w", err)
		}

		frame := e.recordInbound(buf[:n])
		if frame != nil {
			e.stats.inbound.closed.Add(1)
		}
	}

	e.state = StateActive
	if err := a.conn.SetReadDeadline(time.Time{}); err != nil {
		e.state = StateClosed
		return fmt.Errorf("restore descriptor read deadline: %w", err)
	}

	return nil
}

func (e *rawEndpoint) recordInbound(frame []byte) []byte {
	e.stats.receivedFrames.Add(1)
	e.stats.receivedBytes.Add(uint64(len(frame)))

	if err := ValidateFrame(frame); err != nil {
		e.stats.inbound.recordValidation(err)
		return nil
	}

	return frame
}

func (e *rawEndpoint) dispatchLoop(a *attachment) {
	for {
		select {
		case <-a.stop:
			return
		case frame := <-a.rx:
			e.mu.RLock()
			active := e.state == StateActive && e.attachment == a && !e.permanentClose
			dispatcher := e.dispatcher
			e.mu.RUnlock()

			if !active || dispatcher == nil {
				e.stats.inbound.closed.Add(1)
				continue
			}

			packetOptions := gvstack.PacketBufferOptions{}
			packetOptions.Payload = buffer.MakeWithData(frame)
			pkt := gvstack.NewPacketBuffer(packetOptions)
			dispatcher.DeliverNetworkPacket(0, pkt)
			pkt.DecRef()
		}
	}
}

func (e *rawEndpoint) writeLoop(a *attachment) {
	for {
		select {
		case <-a.stop:
			return
		default:
		}

		select {
		case <-a.stop:
			return
		case frame := <-a.tx:
			e.mu.RLock()
			active := e.state == StateActive && e.attachment == a && !e.permanentClose
			e.mu.RUnlock()

			if !active {
				e.stats.outbound.closed.Add(1)
				continue
			}

			if !e.writeFrame(a, frame) {
				return
			}
		}
	}
}

func (e *rawEndpoint) writeFrame(a *attachment, frame []byte) bool {
	var retry *time.Ticker
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()

	for {
		n, err := a.conn.Write(frame)
		if err == nil {
			if n != len(frame) {
				e.stats.outbound.io.Add(1)
				return false
			}

			e.stats.sentFrames.Add(1)
			e.stats.sentBytes.Add(uint64(len(frame)))

			return true
		}

		if stopped(a.stop) {
			return false
		}

		if !errors.Is(err, unix.ENOBUFS) {
			e.stats.outbound.io.Add(1)
			return false
		}

		if retry == nil {
			retry = time.NewTicker(writeRetryInterval)
		}

		select {
		case <-a.stop:
			return false
		case <-retry.C:
		}
	}
}

func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

func (*rawEndpoint) MTU() uint32 {
	return MaxFrameSize
}

func (*rawEndpoint) SetMTU(uint32) {}

func (*rawEndpoint) Capabilities() gvstack.LinkEndpointCapabilities {
	return gvstack.CapabilityNone
}

func (*rawEndpoint) MaxHeaderLength() uint16 {
	return 0
}

func (e *rawEndpoint) LinkAddress() tcpip.LinkAddress {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.linkAddress
}

func (e *rawEndpoint) SetLinkAddress(address tcpip.LinkAddress) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.linkAddress = address
}

func (e *rawEndpoint) WritePackets(packets gvstack.PacketBufferList) (int, tcpip.Error) {
	written := 0

	for _, pkt := range packets.AsSlice() {
		view := pkt.ToView()
		frame := append([]byte(nil), view.AsSlice()...)
		view.Release()

		if err := ValidateFrame(frame); err != nil {
			e.stats.outbound.recordValidation(err)

			if written == 0 {
				if errors.Is(err, ErrFrameTooLarge) {
					return 0, &tcpip.ErrMessageTooLong{}
				}

				return 0, &tcpip.ErrMalformedHeader{}
			}

			return written, nil
		}

		e.mu.RLock()

		a := e.attachment
		if e.state != StateActive || a == nil || e.permanentClose {
			if a == nil {
				e.stats.outbound.detached.Add(1)
			} else {
				e.stats.outbound.closed.Add(1)
			}

			e.mu.RUnlock()

			written++

			continue
		}

		select {
		case a.tx <- frame:
			e.mu.RUnlock()

			written++
		case <-a.stop:
			e.stats.outbound.detached.Add(1)
			e.mu.RUnlock()

			written++
		default:
			e.stats.outbound.queueFull.Add(1)
			e.mu.RUnlock()

			if written == 0 {
				return 0, &tcpip.ErrNoBufferSpace{}
			}

			return written, nil
		}
	}

	return written, nil
}

func (e *rawEndpoint) Attach(dispatcher gvstack.NetworkDispatcher) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.dispatcher = dispatcher
}

func (e *rawEndpoint) IsAttached() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.dispatcher != nil
}

func (*rawEndpoint) Wait() {}

func (*rawEndpoint) ARPHardwareType() header.ARPHardwareType {
	return header.ARPHardwareNone
}

func (*rawEndpoint) AddHeader(*gvstack.PacketBuffer) {}

func (*rawEndpoint) ParseHeader(*gvstack.PacketBuffer) bool {
	return true
}

func (e *rawEndpoint) Close() {
	var action func()

	e.closeOnce.Do(func() {
		e.transition.Lock()
		defer e.transition.Unlock()

		e.mu.Lock()
		e.permanentClose = true
		e.state = StateClosed
		a := e.attachment
		e.attachment = nil
		action = e.onClose

		if a != nil {
			close(a.stop)
			_ = a.conn.Close()
		}
		e.mu.Unlock()

		if a != nil {
			a.wg.Wait()
		}
	})
	// Removing a NIC may call Close again. Invoke the callback outside closeOnce.
	if action != nil {
		action()
	}
}

func (e *rawEndpoint) SetOnCloseAction(action func()) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.onClose = action
}

type endpointStats struct {
	receivedFrames atomic.Uint64
	receivedBytes  atomic.Uint64
	sentFrames     atomic.Uint64
	sentBytes      atomic.Uint64
	inbound        dropCounters
	outbound       dropCounters
}

func (s *endpointStats) snapshot() Stats {
	return Stats{
		ReceivedFrames: s.receivedFrames.Load(),
		ReceivedBytes:  s.receivedBytes.Load(),
		SentFrames:     s.sentFrames.Load(),
		SentBytes:      s.sentBytes.Load(),
		InboundDrops:   s.inbound.snapshot(),
		OutboundDrops:  s.outbound.snapshot(),
	}
}

type dropCounters struct {
	closed    atomic.Uint64
	queueFull atomic.Uint64
	oversize  atomic.Uint64
	malformed atomic.Uint64
	io        atomic.Uint64
	detached  atomic.Uint64
}

func (s *dropCounters) recordValidation(err error) {
	if errors.Is(err, ErrFrameTooLarge) {
		s.oversize.Add(1)
		return
	}

	s.malformed.Add(1)
}

func (s *dropCounters) snapshot() DropStats {
	return DropStats{
		Closed:    s.closed.Load(),
		QueueFull: s.queueFull.Load(),
		Oversize:  s.oversize.Load(),
		Malformed: s.malformed.Load(),
		IO:        s.io.Load(),
		Detached:  s.detached.Load(),
	}
}
