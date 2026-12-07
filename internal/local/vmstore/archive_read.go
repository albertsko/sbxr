package vmstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

type archiveContents struct {
	manifestData []byte
	configData   []byte
	diskSize     int64
	diskDigest   string
}

func readImportArchive(ctx context.Context, input io.Reader, disk *os.File) (archiveContents, error) {
	decoder, err := zstd.NewReader(archiveContextReader{ctx: ctx, reader: input}, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(8<<20), zstd.WithDecoderMaxMemory(64<<20))
	if err != nil {
		return archiveContents{}, fmt.Errorf("open import decompressor: %w", err)
	}
	defer decoder.Close()

	var contents archiveContents

	seen := make(map[string]bool, 3)

	for {
		if err := ctx.Err(); err != nil {
			return archiveContents{}, fmt.Errorf("read import archive: %w", err)
		}

		header, err := readArchiveHeader(decoder)
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return archiveContents{}, err
		}

		if seen[header.Name] {
			return archiveContents{}, fmt.Errorf("duplicate archive member %q", header.Name)
		}

		seen[header.Name] = true

		if header.Name == archiveDiskName {
			contents.diskSize = header.Size
			contents.diskDigest, err = copySparse(ctx, disk, decoder, header.Size)
		} else {
			var data []byte

			data, err = io.ReadAll(io.LimitReader(decoder, header.Size))
			if err == nil && int64(len(data)) != header.Size {
				err = io.ErrUnexpectedEOF
			}

			if header.Name == archiveManifestName {
				contents.manifestData = data
			} else {
				contents.configData = data
			}
		}

		if err != nil {
			return archiveContents{}, fmt.Errorf("read archive member %s: %w", header.Name, err)
		}

		if err := readImportPadding(decoder, header.Size); err != nil {
			return archiveContents{}, err
		}
	}

	if len(seen) != 3 {
		return archiveContents{}, errors.New("archive requires manifest.json, vm.json and disk.raw")
	}

	tail, err := io.ReadAll(io.LimitReader(decoder, 1))
	if err != nil {
		return archiveContents{}, fmt.Errorf("finish import compression stream: %w", err)
	}

	if len(tail) != 0 {
		return archiveContents{}, errors.New("unexpected decoded data after archive terminator")
	}

	return contents, nil
}

func readImportPadding(reader io.Reader, size int64) error {
	var padding [512]byte

	length := (512 - size%512) % 512
	if _, err := io.ReadFull(reader, padding[:length]); err != nil {
		return fmt.Errorf("read archive padding: %w", err)
	}

	if padding != [512]byte{} {
		return errors.New("archive padding must be zero")
	}

	return nil
}

type archiveContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r archiveContextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, fmt.Errorf("read compressed import: %w", err)
	}

	return r.reader.Read(data) //nolint:wrapcheck // Preserve the source's exact EOF semantics for zstd.
}
