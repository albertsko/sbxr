package kernel_test

import "encoding/binary"

func armImage() []byte {
	data := make([]byte, 128)
	copy(data[56:], "ARM\x64")
	binary.LittleEndian.PutUint64(data[16:], 4096)
	binary.LittleEndian.PutUint64(data[24:], 2)

	return data
}
