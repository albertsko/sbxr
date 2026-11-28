package link_test

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/albertsko/sbxr/internal/host/network/link"
)

func TestValidateFrame(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		frame []byte
		want  error
	}{
		{name: "ARP", frame: arpFrame()},
		{name: "IPv4", frame: ipv4Frame()},
		{name: "IPv6", frame: ipv6Frame()},
		{name: "short Ethernet", frame: make([]byte, 13), want: link.ErrFrameTooShort},
		{name: "oversize", frame: make([]byte, link.MaxFrameSize+1), want: link.ErrFrameTooLarge},
		{name: "unsupported EtherType", frame: ethernetFrame(0x88b5, nil), want: link.ErrUnsupportedEtherType},
		{name: "tagged", frame: ethernetFrame(0x8100, make([]byte, 46)), want: link.ErrUnsupportedEtherType},
		{name: "short ARP", frame: ethernetFrame(0x0806, make([]byte, 27)), want: link.ErrFrameTooShort},
		{name: "invalid ARP hardware", frame: invalidARPFrame(), want: link.ErrMalformedFrame},
		{name: "short IPv4", frame: ethernetFrame(0x0800, make([]byte, 19)), want: link.ErrFrameTooShort},
		{name: "invalid IPv4 version", frame: mutate(ipv4Frame(), 14, 0x65), want: link.ErrMalformedFrame},
		{name: "invalid IPv4 header size", frame: mutate(ipv4Frame(), 14, 0x44), want: link.ErrMalformedFrame},
		{name: "invalid IPv4 total size", frame: mutate(ipv4Frame(), 17, 21), want: link.ErrMalformedFrame},
		{name: "short IPv6", frame: ethernetFrame(0x86dd, make([]byte, 39)), want: link.ErrFrameTooShort},
		{name: "invalid IPv6 version", frame: mutate(ipv6Frame(), 14, 0x40), want: link.ErrMalformedFrame},
		{name: "invalid IPv6 payload size", frame: mutate(ipv6Frame(), 19, 1), want: link.ErrMalformedFrame},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := link.ValidateFrame(tt.frame)
			if !errors.Is(err, tt.want) {
				t.Fatalf("ValidateFrame() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestValidateFrameMTUBoundary(t *testing.T) {
	t.Parallel()

	packet := make([]byte, link.IPMTU)
	packet[0] = 0x45
	binary.BigEndian.PutUint16(packet[2:4], link.IPMTU)

	frame := ethernetFrame(0x0800, packet)
	if got := len(frame); got != link.MaxFrameSize {
		t.Fatalf("frame size = %d, want %d", got, link.MaxFrameSize)
	}

	if err := link.ValidateFrame(frame); err != nil {
		t.Fatalf("ValidateFrame() error = %v", err)
	}
}

func FuzzValidateFrame(f *testing.F) {
	for _, seed := range [][]byte{
		nil,
		arpFrame(),
		ipv4Frame(),
		ipv6Frame(),
		make([]byte, link.MaxFrameSize),
		make([]byte, link.MaxFrameSize+1),
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, frame []byte) {
		err := link.ValidateFrame(frame)
		if err == nil && (len(frame) < 14 || len(frame) > link.MaxFrameSize) {
			t.Fatalf("ValidateFrame() accepted frame of size %d", len(frame))
		}
	})
}

func ethernetFrame(etherType uint16, payload []byte) []byte {
	frame := make([]byte, 14+len(payload))
	copy(frame[0:6], []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0x01})
	copy(frame[6:12], []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xee})
	binary.BigEndian.PutUint16(frame[12:14], etherType)
	copy(frame[14:], payload)

	return frame
}

func arpFrame() []byte {
	packet := make([]byte, 28)
	binary.BigEndian.PutUint16(packet[0:2], 1)
	binary.BigEndian.PutUint16(packet[2:4], 0x0800)
	packet[4] = 6
	packet[5] = 4
	binary.BigEndian.PutUint16(packet[6:8], 1)

	return ethernetFrame(0x0806, packet)
}

func invalidARPFrame() []byte {
	frame := arpFrame()
	frame[15] = 2

	return frame
}

func ipv4Frame() []byte {
	packet := make([]byte, 20)
	packet[0] = 0x45
	binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))

	return ethernetFrame(0x0800, packet)
}

func ipv6Frame() []byte {
	packet := make([]byte, 40)
	packet[0] = 0x60

	return ethernetFrame(0x86dd, packet)
}

func mutate(frame []byte, offset int, value byte) []byte {
	clone := append([]byte(nil), frame...)
	clone[offset] = value

	return clone
}
