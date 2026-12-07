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
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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
		if err := s.Export(t.Context(), name, filename); err != nil {
			t.Fatal(err)
		}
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
		if err != nil || !result.Published {
			t.Fatalf("import: %+v %v", result, err)
		}
	case archiveInherit:
		lock := os.NewFile(4, "inherited-lock")
		defer lock.Close()

		if _, err := decoder.ReadValue(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown guarded archive operation")
	}
}

type archiveChild struct {
	command *exec.Cmd
	gate    io.WriteCloser
	output  bytes.Buffer
	waited  bool
}

func startArchiveChild(t *testing.T, s Store, operation, name, filename string, lock *os.File) *archiveChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)

	child := &archiveChild{command: exec.CommandContext(ctx, os.Args[0], "-test.run=^TestArchiveHelperProcess$")}

	child.command.Env = append(os.Environ(), "SBXR_ARCHIVE_HELPER=1")
	child.command.Stdout, child.command.Stderr = &child.output, &child.output

	ready, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	defer writer.Close()

	child.command.ExtraFiles = []*os.File{writer}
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

	t.Cleanup(func() {
		child.gate.Close()

		if !child.waited {
			_ = child.command.Process.Kill()
			_ = child.command.Wait()
		}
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
	c.waited = true
	return c.command.Wait() //nolint:wrapcheck // Tests inspect the actual child exit status.
}

func stopAtArchiveStage(t *testing.T, child *archiveChild, pattern string) string {
	t.Helper()

	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()

	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()

	for {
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

		hash := sha256.New()
		_, err = io.Copy(hash, file)
		file.Close()

		if err != nil {
			t.Fatal(err)
		}

		copy(digests[i][:], hash.Sum(nil))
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

	lock, err := s.Lock(archiveSourceName)
	if err != nil {
		t.Fatalf("file-size failure retained lock: %v", err)
	}

	lock.Close()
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

	lock, err := s.Lock(archiveTargetName)
	if err != nil {
		t.Fatalf("import I/O failure retained lock: %v", err)
	}

	lock.Close()
}

func TestArchiveOperationOwnsLock(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveExport, archiveImport, archiveInherit} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			s := archiveSource(t)
			name := archiveSourceName
			root := t.TempDir()
			path := filepath.Join(root, "archive.zst")
			pattern := filepath.Join(root, ".sbxr-export-*")

			if operation == archiveImport {
				name, path = archiveTargetName, filename
				pattern = filepath.Join(s.State, "vms", ".target.stage-*")
			}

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

			lock, err := s.Lock(name)
			if err != nil {
				t.Fatalf("lock remained held after child exit: %v", err)
			}

			lock.Close()

			after, err := os.Stat(lockPath)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("stable lock file replaced: %v", err)
			}
		})
	}
}

func TestArchiveInterruptedPublication(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			s := archiveSource(t)
			name, path := archiveSourceName, filepath.Join(t.TempDir(), "archive.zst")

			pattern := filepath.Join(filepath.Dir(path), ".sbxr-export-*")
			if operation == archiveImport {
				name, path = archiveTargetName, filename
				pattern = filepath.Join(s.State, "vms", ".target.stage-*")
			}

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

				assertCompleteImport(t, s, name)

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

func assertCompleteImport(t *testing.T, s Store, name string) {
	t.Helper()

	config, err := s.Read(name)
	if err != nil || config.Autostart || len(config.Credentials) != 0 {
		t.Fatalf("imported config not sanitized: %+v %v", config, err)
	}

	info, err := os.Stat(filepath.Join(s.State, "vms", name, archiveDiskName))
	if err != nil || info.Size() != 1<<30 || info.Mode().Perm() != 0o600 {
		t.Fatalf("incomplete imported disk: %v %v", info, err)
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

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			s := archiveSource(t)

			path, name := filename, archiveTargetName
			if operation == archiveExport {
				path, name = filepath.Join(t.TempDir(), "archive.zst"), archiveSourceName
				if err := s.Create("second", importConfig(), func(string, *os.File) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}

			first := startArchiveChild(t, s, operation, name, path, nil)
			if operation == archiveExport {
				name = "second"
			}

			second := startArchiveChild(t, s, operation, name, path, nil)
			first.release(t)
			second.release(t)

			a, b := first.wait(), second.wait()
			if (a == nil) == (b == nil) {
				t.Fatalf("want one complete winner, got %v, %v\n%s\n%s", a, b, &first.output, &second.output)
			}

			loser := &first.output
			if a == nil {
				loser = &second.output
			}

			if !bytes.Contains(loser.Bytes(), []byte("exist")) && !bytes.Contains(loser.Bytes(), []byte("busy")) {
				t.Fatalf("unexpected losing error: %s", loser)
			}

			if operation == archiveImport {
				assertCompleteImport(t, s, archiveTargetName)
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
			s := archiveSource(t)
			name, path := archiveTargetName, filename
			target := filepath.Join(s.State, "vms", name)

			pattern := filepath.Join(s.State, "vms", ".target.stage-*")
			if operation == archiveExport {
				name, path = archiveSourceName, filepath.Join(t.TempDir(), "archive.zst")
				target = path
				pattern = filepath.Join(filepath.Dir(path), ".sbxr-export-*")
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

			if err := child.wait(); err == nil || !bytes.Contains(child.output.Bytes(), []byte("exist")) {
				t.Fatalf("late collision was not rejected: %v\n%s", err, &child.output)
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

			lock, err := s.Lock(name)
			if err != nil {
				t.Fatalf("collision retained lock: %v", err)
			}

			lock.Close()
		})
	}
}

func TestArchiveCancellationDuringCopy(t *testing.T) {
	t.Parallel()

	filename, _ := importFixture(t, []string{archiveConfigName, archiveDiskName, archiveManifestName}, nil)
	for _, operation := range []string{archiveImport, archiveExport} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			s := archiveSource(t)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			name, path := archiveTargetName, filename

			pattern := filepath.Join(s.State, "vms", ".target.stage-*")
			if operation == archiveExport {
				name, path = archiveSourceName, filepath.Join(t.TempDir(), "archive.zst")
				pattern = filepath.Join(filepath.Dir(path), ".sbxr-export-*")
			}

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
				if !errors.Is(err, context.Canceled) {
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

			lock, err := s.Lock(name)
			if err != nil {
				t.Fatalf("cancellation retained lock: %v", err)
			}

			lock.Close()
		})
	}
}
