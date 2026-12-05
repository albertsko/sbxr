// Package link provides an Ethernet link endpoint over a Unix datagram socket.
package link

import (
	"encoding/binary"
	"errors"

	"github.com/albertsko/sbxr/internal/proto/guestapi"
)

const (
	IPMTU        = guestapi.NetworkMTU        // IPMTU is the maximum IPv4 or IPv6 packet size carried by the link.
	MaxFrameSize = IPMTU + ethernetHeaderSize // MaxFrameSize is the IP MTU plus an untagged Ethernet header.

	ethernetHeaderSize = 14
	etherTypeIPv4      = 0x0800
	etherTypeARP       = 0x0806
	etherTypeIPv6      = 0x86dd
)

var (
	// ErrFrameTooShort indicates that a frame lacks a complete supported header.
	ErrFrameTooShort = errors.New("ethernet frame is too short")
	// ErrFrameTooLarge indicates that a frame exceeds MaxFrameSize.
	ErrFrameTooLarge = errors.New("ethernet frame exceeds maximum size")
	// ErrUnsupportedEtherType indicates that a frame is not ARP, IPv4, or IPv6.
	ErrUnsupportedEtherType = errors.New("unsupported Ethernet frame type")
	// ErrMalformedFrame indicates that a supported frame has inconsistent fields.
	ErrMalformedFrame = errors.New("malformed Ethernet frame")
)

// ValidateFrame validates one untagged Ethernet frame.
func ValidateFrame(frame []byte) error {
	if len(frame) < ethernetHeaderSize {
		return ErrFrameTooShort
	}

	if len(frame) > MaxFrameSize {
		return ErrFrameTooLarge
	}

	payload := frame[ethernetHeaderSize:]
	switch binary.BigEndian.Uint16(frame[12:14]) {
	case etherTypeARP:
		return validateARP(payload)
	case etherTypeIPv4:
		return validateIPv4(payload)
	case etherTypeIPv6:
		return validateIPv6(payload)
	default:
		return ErrUnsupportedEtherType
	}
}

func validateARP(packet []byte) error {
	const arpSize = 28
	if len(packet) < arpSize {
		return ErrFrameTooShort
	}

	if binary.BigEndian.Uint16(packet[0:2]) != 1 ||
		binary.BigEndian.Uint16(packet[2:4]) != etherTypeIPv4 ||
		packet[4] != 6 ||
		packet[5] != 4 {
		return ErrMalformedFrame
	}

	operation := binary.BigEndian.Uint16(packet[6:8])
	if operation != 1 && operation != 2 {
		return ErrMalformedFrame
	}

	return nil
}

func validateIPv4(packet []byte) error {
	const minimumIPv4HeaderSize = 20
	if len(packet) < minimumIPv4HeaderSize {
		return ErrFrameTooShort
	}

	if packet[0]>>4 != 4 {
		return ErrMalformedFrame
	}

	headerSize := int(packet[0]&0x0f) * 4
	if headerSize < minimumIPv4HeaderSize || headerSize > len(packet) {
		return ErrMalformedFrame
	}

	totalSize := int(binary.BigEndian.Uint16(packet[2:4]))
	if totalSize < headerSize || totalSize > len(packet) {
		return ErrMalformedFrame
	}

	return nil
}

func validateIPv6(packet []byte) error {
	const ipv6HeaderSize = 40
	if len(packet) < ipv6HeaderSize {
		return ErrFrameTooShort
	}

	if packet[0]>>4 != 6 {
		return ErrMalformedFrame
	}

	totalSize := ipv6HeaderSize + int(binary.BigEndian.Uint16(packet[4:6]))
	if totalSize > len(packet) {
		return ErrMalformedFrame
	}

	return nil
}
