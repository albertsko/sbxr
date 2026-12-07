package vmstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/albertsko/sbxr/internal/vm"
)

const (
	archiveExport      = "export"
	archiveImport      = "import"
	archiveInherit     = "inherit"
	archiveSourceName  = "source"
	archiveTargetName  = "target"
	archiveExportLimit = "export with file limit"
	archiveImportLimit = "import with file limit"
)

type archiveChildRequest struct {
	State, Operation, Name, Filename string
}

func TestArchiveHelperProcess(t *testing.T) {
	t.Parallel()

	if os.Getenv("SBXR_ARCHIVE_HELPER") != "1" {
		return
	}

	decoder := jsontext.NewDecoder(os.Stdin)

	var request archiveChildRequest
	if err := json.UnmarshalDecode(decoder, &request); err != nil {
		t.Fatal(err)
	}

	s := Store{State: request.State, Run: testRunDir}

	ready := os.NewFile(3, "ready")
	if _, err := ready.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}

	ready.Close()

	if _, err := decoder.ReadValue(); err != nil {
		t.Fatal(err)
	}

	name, filename := request.Name, request.Filename
	switch request.Operation {
	case archiveExport:
		reportArchiveOutcome(t, s.Export(t.Context(), name, filename))
	case archiveExportLimit:
		info, err := os.Stat(filename + ".reference")
		if err != nil {
			t.Fatal(err)
		}

		signal.Ignore(unix.SIGXFSZ)

		if err := unix.Setrlimit(
			unix.RLIMIT_FSIZE,
			&unix.Rlimit{Cur: uint64(info.Size() - 1), Max: uint64(info.Size() - 1)},
		); err != nil {
			t.Fatal(err)
		}

		err = s.Export(t.Context(), name, filename)
		if !errors.Is(err, unix.EFBIG) || !strings.Contains(err.Error(), "close export compressor") {
			t.Fatalf("compressor close lost file-size error: %v", err)
		}
	case archiveImportLimit:
		signal.Ignore(unix.SIGXFSZ)

		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 1 << 20, Max: 1 << 20}); err != nil {
			t.Fatal(err)
		}

		result, err := s.Import(t.Context(), filename, name)
		if !errors.Is(err, unix.EFBIG) || result.Published {
			t.Fatalf("import lost file-size error: %+v %v", result, err)
		}
	case archiveImport:
		result, err := s.Import(t.Context(), filename, name)
		if err == nil && !result.Published {
			t.Fatal("successful import did not publish")
		}

		reportArchiveOutcome(t, err)
	case archiveInherit:
		lock := os.NewFile(5, "inherited-lock")
		defer lock.Close()

		if _, err := decoder.ReadValue(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown guarded archive operation")
	}
}

type archiveOutcome string

const (
	archivePublished archiveOutcome = "published"
	archiveCollision archiveOutcome = "collision"
	archiveBusy      archiveOutcome = "busy"
)

func reportArchiveOutcome(t *testing.T, err error) {
	t.Helper()

	outcome := archivePublished

	switch {
	case errors.Is(err, os.ErrExist):
		outcome = archiveCollision
	case errors.Is(err, ErrBusy):
		outcome = archiveBusy
	case err != nil:
		t.Fatal(err)
	}

	result := os.NewFile(4, "outcome")
	defer result.Close()

	if _, err := result.WriteString(string(outcome)); err != nil {
		t.Fatal(err)
	}
}

type archiveChild struct {
	command *exec.Cmd
	gate    io.WriteCloser
	output  bytes.Buffer
	done    chan struct{}
	err     error
	outcome archiveOutcome
}

func startArchiveChild(t *testing.T, s Store, operation, name, filename string, lock *os.File) *archiveChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)

	child := &archiveChild{
		command: exec.CommandContext(ctx, os.Args[0], "-test.run=^TestArchiveHelperProcess$"),
		done:    make(chan struct{}),
	}

	child.command.Env = append(os.Environ(), "SBXR_ARCHIVE_HELPER=1")
	child.command.Stdout, child.command.Stderr = &child.output, &child.output

	ready, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	defer writer.Close()

	resultReader, resultWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = resultReader.Close() })

	defer resultWriter.Close()

	child.command.ExtraFiles = []*os.File{writer, resultWriter}
	if lock != nil {
		child.command.ExtraFiles = append(child.command.ExtraFiles, lock)
	}

	child.gate, err = child.command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := child.command.Start(); err != nil {
		t.Fatal(err)
	}

	resultWriter.Close()

	go func() {
		defer close(child.done)
		defer resultReader.Close()

		waitErr := child.command.Wait()
		data, readErr := io.ReadAll(resultReader)
		child.err = errors.Join(waitErr, readErr)
		child.outcome = archiveOutcome(data)
	}()

	t.Cleanup(func() {
		child.gate.Close()

		select {
		case <-child.done:
		default:
			_ = child.command.Process.Kill()
		}

		<-child.done
	})
	writer.Close()

	if err := json.MarshalWrite(child.gate, archiveChildRequest{
		State: s.State, Operation: operation, Name: name, Filename: filename,
	}); err != nil {
		t.Fatal(err)
	}

	if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	var signal [1]byte
	if _, err := io.ReadFull(ready, signal[:]); err != nil {
		t.Fatalf("child did not reach process barrier: %v", err)
	}

	return child
}

func (c *archiveChild) release(t *testing.T) {
	t.Helper()

	if _, err := c.gate.Write([]byte("true\n")); err != nil {
		t.Fatal(err)
	}
}

func (c *archiveChild) wait() error {
	<-c.done
	return c.err
}

func stopAtArchiveStage(t *testing.T, child *archiveChild, pattern string) string {
	t.Helper()

	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()

	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-child.done:
			t.Fatalf("child exited before its archive stage was observed: %v\n%s", child.err, &child.output)
		default:
		}

		stages, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}

		if len(stages) == 1 {
			if err := child.command.Process.Signal(unix.SIGSTOP); err != nil {
				t.Fatal(err)
			}

			return stages[0]
		}

		select {
		case <-child.done:
			t.Fatalf("child exited before its archive stage was observed: %v\n%s", child.err, &child.output)
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("no owned archive stage observed before deadline")
		}
	}
}

func archiveSource(t *testing.T) Store {
	t.Helper()

	s := importStore(t)
	if err := s.Create(archiveSourceName, importConfig(), func(string, *os.File) error { return nil }); err != nil {
		t.Fatal(err)
	}

	before := sourceDigests(t, s)
	t.Cleanup(func() {
		if after := sourceDigests(t, s); before != after {
			t.Fatal("archive operation changed source disk or config")
		}
	})

	return s
}

func sourceDigests(t *testing.T, s Store) [2][32]byte {
	t.Helper()

	var digests [2][32]byte

	for i, name := range []string{archiveConfigName, archiveDiskName} {
		file, err := os.Open(filepath.Join(s.State, "vms", archiveSourceName, name))
		if err != nil {
			t.Fatal(err)
		}

		digests[i] = archiveFileDigest(t, file)
		file.Close()
	}

	return digests
}

func TestArchiveCompressorCloseIOFailure(t *testing.T) {
	t.Parallel()
	s := archiveSource(t)

	filename := filepath.Join(t.TempDir(), "archive.zst")
	if err := s.Export(t.Context(), archiveSourceName, filename+".reference"); err != nil {
		t.Fatal(err)
	}

	child := startArchiveChild(t, s, archiveExportLimit, archiveSourceName, filename, nil)
	child.release(t)

	if err := child.wait(); err != nil {
		t.Fatalf("file-size limit child: %v\n%s", err, &child.output)
	}

	if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed compressor published an archive: %v", err)
	}

	stages, err := filepath.Glob(filepath.Join(filepath.Dir(filename), ".sbxr-export-*"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("file-size failure retained stages: %v %v", stages, err)
	}

	assertLockReleased(t, s, archiveSourceName)
}

func TestArchiveImportFileSizeFailure(t *testing.T) {
	t.Parallel()
	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)

	before, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}

	s := importStore(t)
	child := startArchiveChild(t, s, archiveImportLimit, archiveTargetName, filename, nil)
	child.release(t)

	if err := child.wait(); err != nil {
		t.Fatalf("import file-size limit child: %v\n%s", err, &child.output)
	}

	assertImportAbsent(t, s, archiveTargetName)

	after, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("I/O failure changed archive source: %v", err)
	}

	assertLockReleased(t, s, archiveTargetName)
}

func TestArchiveOperationOwnsLock(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveExport, archiveImport, archiveInherit} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			s := importStore(t)
			if operation != archiveImport {
				s = archiveSource(t)
			}

			name, path, pattern := archiveOpTarget(t, s, operation, filename)
			root := filepath.Dir(path)

			var inherited *os.File

			if operation == archiveInherit {
				var err error

				inherited, err = s.Lock(name)
				if err != nil {
					t.Fatal(err)
				}
				defer inherited.Close()
			}

			child := startArchiveChild(t, s, operation, name, path, inherited)
			child.release(t)

			if inherited != nil {
				inherited.Close()
			} else {
				stopAtArchiveStage(t, child, pattern)
			}

			lockPath := filepath.Join(s.State, "locks", name+".lock")

			before, err := os.Stat(lockPath)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := os.Stat(filepath.Join(s.Run, "vms", name, "ctl.sock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fixture unexpectedly has a control socket: %v", err)
			}

			contenders := map[string]func() error{
				"create": func() error {
					return s.Create(name, importConfig(), func(string, *os.File) error { return nil })
				},
				"remove":      func() error { return s.Remove(name) },
				"config":      func() error { return s.SetAutostart(name, false) },
				archiveExport: func() error { return s.Export(t.Context(), name, filepath.Join(root, "other.zst")) },
				archiveImport: func() error { _, err := s.Import(t.Context(), filename, name); return err },
				"start lock": func() error {
					lock, err := s.Lock(name)
					if lock != nil {
						lock.Close()
					}

					return err
				},
			}
			for label, contender := range contenders {
				if err := contender(); !errors.Is(err, ErrBusy) {
					t.Fatalf("%s during %s: %v, want ErrBusy", label, operation, err)
				}
			}

			if err := child.command.Process.Kill(); err != nil {
				t.Fatal(err)
			}

			if err := child.wait(); err == nil {
				t.Fatal("killed helper succeeded")
			}

			assertLockReleased(t, s, name)

			after, err := os.Stat(lockPath)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("stable lock file replaced: %v", err)
			}
		})
	}
}

func TestArchiveInterruptedPublication(t *testing.T) {
	t.Parallel()

	filename, wantConfig := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)

	wantDigest := archiveFixtureDigest(t, filename)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			s := archiveSource(t)
			name, path, pattern := archiveOpTarget(t, s, operation, filename)

			child := startArchiveChild(t, s, operation, name, path, nil)
			child.release(t)

			stage := stopAtArchiveStage(t, child, pattern)
			if err := child.command.Process.Kill(); err != nil {
				t.Fatal(err)
			}

			if err := child.wait(); err == nil {
				t.Fatal("killed helper succeeded")
			}

			if _, err := os.Stat(stage); err != nil {
				t.Fatalf("owned stage not observed at interruption: %v", err)
			}

			names, err := s.Names()
			if err != nil || !slices.Equal(names, []string{archiveSourceName}) {
				t.Fatalf("stage exposed as VM: %v %v", names, err)
			}

			if operation == archiveImport {
				assertImportAbsentTarget(t, s, name)

				result, err := s.Import(t.Context(), path, name)
				if err != nil || !result.Published {
					t.Fatalf("same-name import retry: %+v %v", result, err)
				}

				assertCompleteImport(t, s, name, wantConfig, wantDigest)

				if _, err := os.Stat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("abandoned import stage retained: %v", err)
				}
			} else {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("partial export visible: %v", err)
				}

				if err := s.Export(t.Context(), name, path); err != nil {
					t.Fatalf("same-name export retry: %v", err)
				}

				verifyArchiveFile(t, path)
			}
		})
	}
}

func assertImportAbsentTarget(t *testing.T, s Store, name string) {
	t.Helper()

	if _, err := os.Lstat(filepath.Join(s.State, "vms", name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial VM visible: %v", err)
	}
}

func assertCompleteImport(t *testing.T, s Store, name string, want vm.Config, wantDigest [32]byte) {
	t.Helper()

	want.Autostart = false
	want.Credentials = []vm.Credential{}

	config, err := s.Read(name)
	if err != nil || !reflect.DeepEqual(config, want) {
		t.Fatalf("imported config not sanitized: %+v %v", config, err)
	}

	info, err := os.Stat(filepath.Join(s.State, "vms", name, archiveDiskName))
	if err != nil || info.Size() != 1<<30 || info.Mode().Perm() != 0o600 {
		t.Fatalf("incomplete imported disk: %v %v", info, err)
	}

	disk, err := os.Open(filepath.Join(s.State, "vms", name, archiveDiskName))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	if got := archiveFileDigest(t, disk); got != wantDigest {
		t.Fatalf("imported disk digest=%x, want %x", got, wantDigest)
	}
}

func verifyArchiveFile(t *testing.T, filename string) {
	t.Helper()

	input, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	disk, err := os.Create(filepath.Join(t.TempDir(), "verify.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	contents, err := readImportArchive(t.Context(), input, disk)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := verifyImport(contents); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveConcurrentPublication(t *testing.T) {
	t.Parallel()

	filename, wantConfig := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)

	wantDigest := archiveFixtureDigest(t, filename)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			s := importStore(t)
			if operation == archiveExport {
				s = archiveSource(t)
				if err := s.Create("second", importConfig(), func(string, *os.File) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}

			name, path, _ := archiveOpTarget(t, s, operation, filename)

			first := startArchiveChild(t, s, operation, name, path, nil)
			if operation == archiveExport {
				name = "second"
			}

			second := startArchiveChild(t, s, operation, name, path, nil)
			first.release(t)
			second.release(t)

			for _, child := range []*archiveChild{first, second} {
				if err := child.wait(); err != nil {
					t.Fatalf("publication child: %v\n%s", err, &child.output)
				}
			}

			outcomes := []archiveOutcome{first.outcome, second.outcome}
			if (first.outcome == archivePublished) == (second.outcome == archivePublished) {
				t.Fatalf("want one published winner, got %v", outcomes)
			}

			for _, outcome := range outcomes {
				if outcome != archivePublished && outcome != archiveCollision && outcome != archiveBusy {
					t.Fatalf("unexpected publication outcome %q", outcome)
				}
			}

			if operation == archiveImport {
				assertCompleteImport(t, s, archiveTargetName, wantConfig, wantDigest)
			} else {
				verifyArchiveFile(t, path)
			}
		})
	}
}

func TestArchiveLatePublicationCollision(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			s := importStore(t)
			if operation == archiveExport {
				s = archiveSource(t)
			}

			name, path, pattern := archiveOpTarget(t, s, operation, filename)

			target := path
			if operation == archiveImport {
				target = filepath.Join(s.State, "vms", name)
			}

			child := startArchiveChild(t, s, operation, name, path, nil)
			child.release(t)
			stopAtArchiveStage(t, child, pattern)

			if operation == archiveImport {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink("outside", target); err != nil {
				t.Fatal(err)
			}

			before, err := os.Lstat(target)
			if err != nil {
				t.Fatal(err)
			}

			if err := child.command.Process.Signal(unix.SIGCONT); err != nil {
				t.Fatal(err)
			}

			if err := child.wait(); err != nil || child.outcome != archiveCollision {
				t.Fatalf("late collision: outcome=%q error=%v\n%s", child.outcome, err, &child.output)
			}

			after, err := os.Lstat(target)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("late contender replaced: %v", err)
			}

			if operation == archiveImport {
				entries, err := os.ReadDir(target)
				if err != nil || len(entries) != 0 {
					t.Fatalf("empty target acquired partial VM files: %v %v", entries, err)
				}
			}

			stages, err := filepath.Glob(pattern)
			if err != nil || len(stages) != 0 {
				t.Fatalf("collision retained stages: %v %v", stages, err)
			}

			assertLockReleased(t, s, name)
		})
	}
}

func TestArchiveCancellationDuringCopy(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()

			s := importStore(t)
			if operation == archiveExport {
				s = archiveSource(t)
			}

			name, path, pattern := archiveOpTarget(t, s, operation, filename)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			result := make(chan error, 1)

			go func() {
				if operation == archiveExport {
					result <- s.Export(ctx, name, path)
					return
				}

				published, err := s.Import(ctx, path, name)
				if published.Published {
					err = errors.New("canceled import published")
				}

				result <- err
			}()

			deadline := time.NewTimer(10 * time.Second)
			defer deadline.Stop()

			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()

		observing:
			for {
				stages, err := filepath.Glob(pattern)
				if err != nil {
					t.Fatal(err)
				}

				if len(stages) == 1 {
					cancel()
					break observing
				}

				select {
				case <-tick.C:
				case err := <-result:
					t.Fatalf("copy ended before its stage was observed: %v", err)
				case <-deadline.C:
					t.Fatal("no copy stage observed before cancellation deadline")
				}
			}

			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), context.Canceled.Error()) {
					t.Fatalf("in-flight cancellation: %v", err)
				}
			case <-deadline.C:
				t.Fatal("copy did not stop after cancellation")
			}

			stages, err := filepath.Glob(pattern)
			if err != nil || len(stages) != 0 {
				t.Fatalf("cancellation retained stages: %v %v", stages, err)
			}

			if operation == archiveImport {
				assertImportAbsentTarget(t, s, name)
			} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("cancellation published archive: %v", err)
			}

			assertLockReleased(t, s, name)
		})
	}
}

func TestArchiveCancellationAfterBlock(t *testing.T) {
	t.Parallel()

	const block = 1 << 20

	source, err := os.Create(filepath.Join(t.TempDir(), "source.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()

	if err := source.Truncate(4 * block); err != nil {
		t.Fatal(err)
	}

	disk, err := os.Create(filepath.Join(t.TempDir(), "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	input := &cancelAfterReader{source: source, remaining: block, cancel: cancel}

	_, err = copySparse(ctx, disk, input, 4*block)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("copy did not report cancellation: %v", err)
	}

	position, err := source.Seek(0, io.SeekCurrent)
	if err != nil || position != block || input.remaining != 0 {
		t.Fatalf(
			"copy continued reading after cancellation: position=%d remaining=%d error=%v",
			position,
			input.remaining,
			err,
		)
	}
}

func archiveOpTarget(t *testing.T, s Store, operation, filename string) (name, path, pattern string) {
	t.Helper()

	if operation == archiveImport {
		return archiveTargetName, filename, filepath.Join(s.State, "vms", ".target.stage-*")
	}

	root := t.TempDir()

	return archiveSourceName, filepath.Join(root, "archive.zst"), filepath.Join(root, ".sbxr-export-*")
}

func assertLockReleased(t *testing.T, s Store, name string) {
	t.Helper()

	lock, err := s.Lock(name)
	if err != nil {
		t.Fatalf("archive operation retained lock: %v", err)
	}

	lock.Close()
}

func archiveFixtureDigest(t *testing.T, filename string) [32]byte {
	t.Helper()

	disk, err := os.Open(filepath.Join(filepath.Dir(filename), archiveSourceName))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()

	return archiveFileDigest(t, disk)
}

func archiveFileDigest(t *testing.T, file *os.File) [32]byte {
	t.Helper()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}

	return [32]byte(hash.Sum(nil))
}
