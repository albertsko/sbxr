package kernel_test

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/albertsko/sbxr/internal/build/kernel"
)

const mib = 1 << 20

func armImage() []byte {
	data := make([]byte, 128)
	copy(data[56:], "ARM\x64")
	binary.LittleEndian.PutUint64(data[16:], 4096)
	binary.LittleEndian.PutUint64(data[24:], 2)

	return data
}

func elfImage() []byte {
	data := make([]byte, 192)
	copy(data, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(data[16:], 2)
	binary.LittleEndian.PutUint16(data[18:], 62)
	binary.LittleEndian.PutUint32(data[20:], 1)
	binary.LittleEndian.PutUint64(data[24:], 16*mib)
	binary.LittleEndian.PutUint64(data[32:], 64)
	binary.LittleEndian.PutUint16(data[52:], 64)
	binary.LittleEndian.PutUint16(data[54:], 56)
	binary.LittleEndian.PutUint16(data[56:], 1)
	binary.LittleEndian.PutUint32(data[64:], 1)
	binary.LittleEndian.PutUint32(data[68:], 5)

	for i, value := range []uint64{176, 0xFFFFFFFF81000000, 16 * mib, 16, 4096, 1} {
		binary.LittleEndian.PutUint64(data[72+i*8:], value)
	}

	return data
}

func initImage() []byte {
	data := append(elfImage(), make([]byte, 224)...)
	binary.LittleEndian.PutUint32(data[68:], 6)
	binary.LittleEndian.PutUint64(data[40:], 192)
	binary.LittleEndian.PutUint16(data[58:], 64)
	binary.LittleEndian.PutUint16(data[60:], 3)
	binary.LittleEndian.PutUint16(data[62:], 1)
	binary.LittleEndian.PutUint32(data[260:], 3)
	binary.LittleEndian.PutUint64(data[280:], 384)
	binary.LittleEndian.PutUint64(data[288:], 12)
	copy(data[384:], "\x00.init.text\x00")
	binary.LittleEndian.PutUint32(data[320:], 1)
	binary.LittleEndian.PutUint32(data[324:], 1)

	for i, value := range []uint64{6, 0xFFFFFFFF81000000, 176, 16} {
		binary.LittleEndian.PutUint64(data[328+i*8:], value)
	}

	return data
}

func TestCheckFormat(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		arch      string
		makeImage func() []byte
		changes   [][3]uint64
	}{
		{testARM64, armImage, [][3]uint64{{8, 8, 4096}, {16, 8, 16}, {16, 8, 510 * mib}, {24, 8, 3}, {56, 8, 0}}},
		{testAMD64, elfImage, [][3]uint64{
			{24, 8, 0xFFFFFFFF81000000},
			{24, 8, 16*mib + 16},
			{72, 8, 177},
			{88, 8, 0},
			{104, 8, 512 * mib},
			{112, 8, 3},
		}},
		{testAMD64, initImage, [][3]uint64{
			{324, 4, 8},
			{328, 8, 3},
			{328, 8, 7},
			{336, 8, 0},
			{344, 8, 175},
			{352, 8, 17},
			{58, 2, 0},
			{385, 1, 'x'},
		}},
	} {
		t.Run(tt.arch, func(t *testing.T) {
			t.Parallel()
			checkError(t, kernel.CheckFormat(tt.arch, tt.makeImage(), 512*mib, mib), nil)

			for _, change := range tt.changes {
				t.Run(fmt.Sprint(change), func(t *testing.T) {
					t.Parallel()

					data := tt.makeImage()

					var value [8]byte
					binary.LittleEndian.PutUint64(value[:], change[2])
					copy(data[change[0]:change[0]+change[1]], value[:change[1]])
					checkError(t, kernel.CheckFormat(tt.arch, data, 512*mib, mib), []string{""})
				})
			}
		})
	}

	data := elfImage()
	copy(data[120:176], data[64:120])
	binary.LittleEndian.PutUint16(data[56:], 2)
	checkError(t, kernel.CheckFormat(testAMD64, data, 512*mib, mib), []string{"overlapping"})
}

func TestUnsignedLayout(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		arch   string
		image  []byte
		ram    uint64
		initrd uint64
		want   []string
	}{
		{"maximum ARM RAM", testARM64, armImage(), ^uint64(0), 0, nil},
		{"maximum ELF RAM", testAMD64, elfImage(), ^uint64(0), mib, nil},
		{"upper initrd", testARM64, armImage(), ^uint64(0), 1 << 63, nil},
		{"ELF low RAM underflow", testAMD64, elfImage(), ^uint64(0), 1 << 63, []string{"outside free guest RAM"}},
		{"ARM reserve underflow", testARM64, armImage(), ^uint64(0), ^uint64(0) - 1, []string{"overlaps"}},
		{"zero RAM", testARM64, armImage(), 0, 0, []string{"invalid guest layout"}},
		{"equal initrd", testARM64, armImage(), ^uint64(0), ^uint64(0), []string{"invalid guest layout"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			checkError(t, kernel.CheckFormat(tt.arch, tt.image, tt.ram, tt.initrd), tt.want)
		})
	}
}
