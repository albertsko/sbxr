package kernel

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"math"
	"slices"
)

const mib = 1 << 20

// CheckFormat validates physical load ranges for libkrun's direct loader.
func CheckFormat(arch string, image []byte, ramBytes, initrdBytes uint64) error {
	if ramBytes == 0 || initrdBytes >= ramBytes {
		return errors.New("invalid guest layout")
	}

	switch arch {
	case archARM64:
		return checkARM(image, ramBytes, initrdBytes)
	case archAMD64:
		return checkELF(image, ramBytes, initrdBytes)
	default:
		return errors.New("unknown architecture")
	}
}

func checkARM(data []byte, ram, initrd uint64) error {
	if len(data) < 64 || string(data[56:60]) != "ARM\x64" {
		return errors.New("not an arm64 Image")
	}

	offset, size, flags := u64(data[8:]), u64(data[16:]), u64(data[24:])
	if offset != 0 {
		return errors.New("direct loader requires zero text offset")
	}

	if flags&7 != 2 {
		//nolint:staticcheck // Keep published diagnostics.
		return errors.New(
			"Image must be little-endian with 4 KiB pages",
		)
	}

	if uint64(len(data)) > size {
		return errors.New("invalid Image file/effective size")
	}

	if ram-initrd < 2*mib {
		return errors.New("Image overlaps initrd or FDT") //nolint:staticcheck // Keep the published diagnostic.
	}

	ceiling := ram - initrd - 2*mib
	if size > ceiling {
		return errors.New("Image overlaps initrd or FDT") //nolint:staticcheck // Keep the published diagnostic.
	}

	return nil
}

type loadSegment struct {
	flags                                                  uint32
	offset, virtual, physical, fileSize, memorySize, align uint64
}

func checkELF(data []byte, ram, initrd uint64) error {
	if len(data) < 64 || string(data[:7]) != "\x7fELF\x02\x01\x01" {
		return errors.New("not ELF64 LE")
	}

	if u16(data[16:]) != 2 || u16(data[18:]) != 62 || u32(data[20:]) != 1 {
		return errors.New("not an amd64 executable")
	}

	entry, table := u64(data[24:]), u64(data[32:])
	if u16(data[52:]) != 64 || u16(data[54:]) != 56 || table < 64 {
		return errors.New("invalid ELF header")
	}

	count := uint64(u16(data[56:]))
	if count == 0 || count == 65535 || !inFile(data, table, count*56) {
		return errors.New("bad PHDR table")
	}

	lowRAM := min(ram, (4096-768)*mib)
	if initrd > lowRAM {
		return errors.New("PT_LOAD outside free guest RAM")
	}

	ceiling := lowRAM - initrd
	ranges := make([][2]uint64, 0, count)
	executable := false

	for i := range count {
		header := data[table+i*56:]
		if u32(header) != 1 {
			continue
		}

		segment := loadSegment{
			flags: u32(header[4:]), offset: u64(header[8:]), virtual: u64(header[16:]),
			physical: u64(header[24:]), fileSize: u64(header[32:]), memorySize: u64(header[40:]),
			align: u64(header[48:]),
		}
		if err := segment.check(data, ceiling); err != nil {
			return err
		}

		if segment.memorySize != 0 {
			ranges = append(ranges, [2]uint64{segment.physical, segment.physical + segment.memorySize})
		}

		if entry >= segment.physical && entry-segment.physical < segment.fileSize {
			delta := entry - segment.physical
			executable = executable || segment.flags&1 != 0 ||
				initTextEntry(data, segment.offset+delta, segment.virtual+delta, segment)
		}
	}

	slices.SortFunc(ranges, func(a, b [2]uint64) int { return cmp.Compare(a[0], b[0]) })

	for i := 1; i < len(ranges); i++ {
		if ranges[i-1][1] > ranges[i][0] {
			return errors.New("overlapping PT_LOAD")
		}
	}

	if !executable {
		return errors.New("physical entry not in executable loaded bytes")
	}

	return nil
}

func (s loadSegment) check(data []byte, ceiling uint64) error {
	if s.fileSize > s.memorySize || !inFile(data, s.offset, s.fileSize) {
		return errors.New("invalid PT_LOAD file bounds")
	}

	if s.memorySize > 0 && s.memorySize-1 > math.MaxUint64-s.virtual {
		return errors.New("PT_LOAD virtual address overflow")
	}

	if s.align >= 2 && (s.align&(s.align-1) != 0 || s.virtual%s.align != s.offset%s.align) {
		return errors.New("invalid PT_LOAD alignment")
	}

	if ceiling < mib || s.physical < mib || s.physical > ceiling ||
		s.memorySize > ceiling-s.physical {
		return errors.New("PT_LOAD outside free guest RAM")
	}

	return nil
}

func initTextEntry(data []byte, fileOffset, virtualEntry uint64, segment loadSegment) bool {
	table, count, stringsIndex := u64(data[40:]), uint64(u16(data[60:])), uint64(u16(data[62:]))
	if u16(data[58:]) != 64 || stringsIndex == 0 || stringsIndex >= count ||
		table < 64 || !inFile(data, table, count*64) {
		return false
	}

	stringsHeader := data[table+stringsIndex*64:]

	offset, size := u64(stringsHeader[24:]), u64(stringsHeader[32:])
	if u32(stringsHeader[4:]) != 3 || !inFile(data, offset, size) {
		return false
	}

	names := data[offset : offset+size]
	for i := range count {
		header := data[table+i*64:]

		name, kind, flags := uint64(u32(header)), u32(header[4:]), u64(header[8:])
		if name >= uint64(len(names)) || !bytes.HasPrefix(names[name:], []byte(".init.text\x00")) ||
			kind != 1 || flags&7 != 6 {
			continue
		}

		virtual, offset, size := u64(header[16:]), u64(header[24:]), u64(header[32:])
		if offset < segment.offset || offset > fileOffset || size <= fileOffset-offset ||
			offset > segment.offset+segment.fileSize || size > segment.offset+segment.fileSize-offset {
			continue
		}

		if virtual <= virtualEntry && virtualEntry-virtual == fileOffset-offset {
			return true
		}
	}

	return false
}

func inFile(data []byte, offset, size uint64) bool {
	return offset <= uint64(len(data)) && size <= uint64(len(data))-offset
}

func u16(data []byte) uint16 { return binary.LittleEndian.Uint16(data) }
func u32(data []byte) uint32 { return binary.LittleEndian.Uint32(data) }
func u64(data []byte) uint64 { return binary.LittleEndian.Uint64(data) }
