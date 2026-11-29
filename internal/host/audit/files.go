package audit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const auditFileName = "audit.log"

func auditPath(dir string) string {
	return filepath.Join(dir, auditFileName)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create audit directory %s: %w", dir, err)
	}

	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect audit directory %s: %w", dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("audit path %s is not a real directory", dir)
	}

	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // Audit directories must be private and traversable.
		return fmt.Errorf("set audit directory mode on %s: %w", dir, err)
	}

	return nil
}

func (log *Log) openCurrentLocked() error {
	file, size, err := openAuditFile(log.path, unix.O_RDWR|unix.O_APPEND|unix.O_CREAT)
	if err != nil {
		return err
	}

	repairedSize, err := repairTornTail(file, size)
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("repair audit log tail: %w", err)
	}

	log.file = file
	log.fileSize = repairedSize

	return nil
}

func openAuditFile(path string, flags int) (*os.File, int64, error) {
	fd, err := unix.Open(path, flags|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open audit file %s: %w", path, err)
	}

	file := os.NewFile(uintptr(fd), path)
	if file == nil {
		_ = unix.Close(fd)
		return nil, 0, fmt.Errorf("open audit file %s: invalid file descriptor", path)
	}

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("inspect audit file %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, 0, fmt.Errorf("audit file %s is not regular", path)
	}

	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("set audit file mode on %s: %w", path, err)
	}

	return file, info.Size(), nil
}

func repairTornTail(file *os.File, size int64) (int64, error) {
	if size == 0 {
		return 0, nil
	}

	var last [1]byte
	if _, err := file.ReadAt(last[:], size-1); err != nil {
		return 0, fmt.Errorf("read final audit byte: %w", err)
	}

	if last[0] == '\n' {
		return size, nil
	}

	const blockSize int64 = 4096

	end := size
	for end > 0 {
		start := max(int64(0), end-blockSize)
		block := make([]byte, end-start)

		if _, err := file.ReadAt(block, start); err != nil {
			return 0, fmt.Errorf("read audit tail: %w", err)
		}

		if index := bytes.LastIndexByte(block, '\n'); index >= 0 {
			repaired := start + int64(index) + 1
			if err := file.Truncate(repaired); err != nil {
				return 0, fmt.Errorf("truncate torn audit line: %w", err)
			}

			return repaired, nil
		}

		end = start
	}

	if err := file.Truncate(0); err != nil {
		return 0, fmt.Errorf("truncate torn audit file: %w", err)
	}

	return 0, nil
}

func (log *Log) loadStateLocked() error {
	paths := log.pathsOldestFirst()

	var highest uint64

	for _, path := range paths {
		err := readEvents(path, func(event Event) error {
			highest = max(highest, event.ID)
			if event.Verdict == "deny" && !event.Gap {
				log.lastDenied[event.Host] = event
			}

			return nil
		})
		if err != nil {
			return fmt.Errorf("recover audit state from %s: %w", path, err)
		}
	}

	log.nextID = highest

	return nil
}

func (log *Log) pathsOldestFirst() []string {
	paths := make([]string, 0, log.options.MaxFiles)
	for index := log.options.MaxFiles - 1; index >= 1; index-- {
		path := log.path + "." + strconv.Itoa(index)
		if _, err := os.Lstat(path); err == nil {
			paths = append(paths, path)
		}
	}

	if _, err := os.Lstat(log.path); err == nil {
		paths = append(paths, log.path)
	}

	return paths
}

func readEvents(path string, visit func(Event) error) error {
	file, _, err := openAuditFile(path, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
	}()

	reader := bufio.NewReaderSize(file, maxLineBytes+1)
	for {
		line, readErr := reader.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			return fmt.Errorf("%w: line exceeds %d bytes", errInvalidEvent, maxLineBytes)
		}

		if errors.Is(readErr, io.EOF) && len(line) == 0 {
			return nil
		}

		if readErr != nil {
			return fmt.Errorf("read audit line: %w", readErr)
		}

		line = line[:len(line)-1]

		event, err := parseEventLine(line)
		if err != nil {
			return err
		}

		if err := visit(event); err != nil {
			return err
		}
	}
}

func (log *Log) queryLocked(
	ctx context.Context,
	filter Filter,
	after uint64,
	limit int,
) ([]Event, uint64, error) {
	events := make([]Event, 0, min(limit, defaultQueryLimit))
	cursor := after

	for _, path := range log.pathsOldestFirst() {
		err := readEvents(path, func(event Event) error {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("audit query context ended: %w", err)
			}

			if event.ID <= after {
				return nil
			}

			if !filter.match(event) && !event.Gap {
				cursor = max(cursor, event.ID)
				return nil
			}

			events = append(events, event)
			cursor = event.ID

			if len(events) >= limit {
				return errQueryLimit
			}

			return nil
		})
		if errors.Is(err, errQueryLimit) {
			return events, cursor, nil
		}

		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, after, fmt.Errorf("query audit log: %w", err)
			}

			return nil, after, fmt.Errorf("query audit file %s: %w", path, err)
		}
	}

	return events, cursor, nil
}

var errQueryLimit = errors.New("audit query limit reached")

func (log *Log) writeRecordLocked(event Event) error {
	if log.file == nil {
		if err := log.openCurrentLocked(); err != nil {
			return err
		}
	}

	line, err := marshalEvent(event)
	if err != nil {
		return err
	}

	if log.fileSize > 0 && log.fileSize+int64(len(line)) > log.options.MaxBytes {
		if err := log.rotateLocked(); err != nil {
			return err
		}
	}

	offset := log.fileSize
	if err := writeAll(log.file, line); err != nil {
		truncateErr := log.file.Truncate(offset)
		return errors.Join(fmt.Errorf("write audit record: %w", err), truncateErr)
	}

	log.fileSize += int64(len(line))

	return nil
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return fmt.Errorf("write audit bytes: %w", err)
		}

		if written <= 0 || written > len(data) {
			return io.ErrShortWrite
		}

		data = data[written:]
	}

	return nil
}

func (log *Log) rotateLocked() error {
	temp, tempPath, err := log.newRotationFileLocked()
	if err != nil {
		return err
	}

	keepTemp := false
	defer func() {
		if keepTemp {
			return
		}

		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()

	if err := log.file.Sync(); err != nil {
		return fmt.Errorf("sync audit log before rotation: %w", err)
	}

	if log.options.MaxFiles == 1 {
		if err := os.Rename(tempPath, log.path); err != nil {
			return fmt.Errorf("replace audit log during rotation: %w", err)
		}
	} else {
		oldest := log.path + "." + strconv.Itoa(log.options.MaxFiles-1)
		if err := removeRegular(oldest); err != nil {
			return err
		}

		for index := log.options.MaxFiles - 2; index >= 1; index-- {
			source := log.path + "." + strconv.Itoa(index)
			destination := log.path + "." + strconv.Itoa(index+1)

			if err := renameIfPresent(source, destination); err != nil {
				return err
			}
		}

		if err := os.Rename(log.path, log.path+".1"); err != nil {
			return fmt.Errorf("rotate current audit log: %w", err)
		}

		if err := os.Rename(tempPath, log.path); err != nil {
			return fmt.Errorf("install new audit log: %w", err)
		}
	}

	old := log.file
	log.file = temp
	log.fileSize = 0
	keepTemp = true

	if err := old.Close(); err != nil {
		return fmt.Errorf("close rotated audit log: %w", err)
	}

	return syncDir(log.dir)
}

func (log *Log) newRotationFileLocked() (*os.File, string, error) {
	temp, err := os.CreateTemp(log.dir, ".audit.log.rotate-*")
	if err != nil {
		return nil, "", fmt.Errorf("create audit rotation file: %w", err)
	}

	path := temp.Name()

	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		_ = os.Remove(path)

		return nil, "", fmt.Errorf("set audit rotation file mode: %w", err)
	}

	info, err := temp.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = temp.Close()
		_ = os.Remove(path)

		if err != nil {
			return nil, "", fmt.Errorf("inspect audit rotation file: %w", err)
		}

		return nil, "", fmt.Errorf("audit rotation file is not regular")
	}

	return temp, path, nil
}

func removeRegular(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect old audit log %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("old audit log %s is not regular", path)
	}

	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove old audit log %s: %w", path, err)
	}

	return nil
}

func renameIfPresent(source, destination string) error {
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect rotated audit log %s: %w", source, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("rotated audit log %s is not regular", source)
	}

	if err := os.Rename(source, destination); err != nil {
		return fmt.Errorf("rotate audit log %s to %s: %w", source, destination, err)
	}

	return nil
}

func syncDir(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open audit directory for sync: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()

	if err := file.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("sync audit directory: %w", err)
	}

	return nil
}

func (log *Log) pruneOldFilesLocked() error {
	entries, err := os.ReadDir(log.dir)
	if err != nil {
		return fmt.Errorf("list audit directory: %w", err)
	}

	for _, entry := range entries {
		prefix := auditFileName + "."

		suffix, ok := bytes.CutPrefix([]byte(entry.Name()), []byte(prefix))
		if !ok {
			continue
		}

		index, err := strconv.Atoi(string(suffix))

		if err != nil || index < log.options.MaxFiles {
			continue
		}

		if err := removeRegular(filepath.Join(log.dir, entry.Name())); err != nil {
			return err
		}
	}

	return nil
}
