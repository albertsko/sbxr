package network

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

// DropStats counts frames dropped for each reason.
type DropStats struct {
	Closed    uint64
	QueueFull uint64
	Oversize  uint64
	Malformed uint64
	IO        uint64
}

// linkStats is a consistent snapshot of endpoint counters.
type linkStats struct {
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

// newEndpoint duplicates the borrowed descriptor and starts one endpoint for its lifetime.
func newEndpoint(file *os.File) (*Endpoint, error) {
	if file == nil {
		return nil, fmt.Errorf("create unixgram endpoint: nil file")
	}

	conn, err := net.FileConn(file)
	if err != nil {
		return nil, fmt.Errorf("duplicate unixgram descriptor: %w", err)
	}

	unixConn, ok := conn.(*net.UnixConn)
	if !ok || unixConn.LocalAddr().Network() != "unixgram" {
		_ = conn.Close()
		return nil, fmt.Errorf("create unixgram endpoint: want Unix datagram socket")
	}

	a := &attachment{
		conn: unixConn,
		stop: make(chan struct{}),
		tx:   make(chan []byte, defaultQueueDepth),
		rx:   make(chan []byte, defaultQueueDepth),
		wg:   sync.WaitGroup{},
	}
	raw := &rawEndpoint{
		mu:             sync.RWMutex{},
		dispatcher:     nil,
		linkAddress:    GatewayMAC,
		attachment:     a,
		permanentClose: false,
		onClose:        nil,
		closeOnce:      sync.Once{},
		stats:          endpointStats{},
	}
	a.wg.Go(func() { raw.readLoop(a) })
	a.wg.Go(func() { raw.dispatchLoop(a) })
	a.wg.Go(func() { raw.writeLoop(a) })

	return &Endpoint{Endpoint: ethernet.New(raw), raw: raw}, nil
}

// SetMTU implements stack.LinkEndpoint. The wire MTU is fixed.
func (e *Endpoint) SetMTU(uint32) {
	e.raw.SetMTU(MaxFrameSize)
}

// Stats returns a snapshot of endpoint counters.
func (e *Endpoint) Stats() linkStats {
	return e.raw.stats.snapshot()
}

type attachment struct {
	conn *net.UnixConn
	stop chan struct{}
	tx   chan []byte
	rx   chan []byte
	wg   sync.WaitGroup
}

type rawEndpoint struct {
	mu sync.RWMutex

	dispatcher     gvstack.NetworkDispatcher
	linkAddress    tcpip.LinkAddress
	attachment     *attachment
	permanentClose bool
	onClose        func()
	closeOnce      sync.Once

	stats endpointStats
}

var _ gvstack.LinkEndpoint = (*rawEndpoint)(nil)

func (e *rawEndpoint) readLoop(a *attachment) {
	buf := make([]byte, MaxFrameSize+1)
	for {
		n, _, _, _, err := a.conn.ReadMsgUnix(buf, nil)
		if err != nil {
			if stopped(a.stop) {
				return
			}

			e.stats.inbound.io.Add(1)

			return
		}

		frame := e.recordInbound(buf[:n])
		if frame == nil {
			continue
		}

		e.mu.RLock()
		active := !e.permanentClose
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
			active := !e.permanentClose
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
			active := !e.permanentClose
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
		if e.permanentClose {
			e.stats.outbound.closed.Add(1)

			e.mu.RUnlock()

			written++

			continue
		}

		select {
		case a.tx <- frame:
			e.mu.RUnlock()

			written++
		case <-a.stop:
			e.stats.outbound.closed.Add(1)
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
		e.mu.Lock()
		e.permanentClose = true
		a := e.attachment
		action = e.onClose

		close(a.stop)
		_ = a.conn.Close()
		e.mu.Unlock()

		a.wg.Wait()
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

func (s *endpointStats) snapshot() linkStats {
	return linkStats{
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
	}
}
