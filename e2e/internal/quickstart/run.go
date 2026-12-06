package quickstart

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	domain = "https.e2e.sbxr.test"
	linux  = "linux"
	darwin = "darwin"
)

type result struct {
	stdout, stderr string
	code           int
}

func validateManagerRuntime(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("XDG_RUNTIME_DIR must be absolute and non-empty")
	}

	return nil
}

type backgroundProcess struct {
	process *os.Process
	reaped  bool
	waitErr error
}

func (r *runner) startBackground(body string) (*backgroundProcess, error) {
	cmd := r.process("sh", "-eu", "-c", body)
	if cmd.Err != nil {
		return nil, fmt.Errorf("background executable: %w", cmd.Err)
	}

	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("background output: %w", err)
	}

	process, err := os.StartProcess(cmd.Path, cmd.Args, &os.ProcAttr{
		Dir: "", Env: cmd.Env, Files: []*os.File{null, null, null}, Sys: cmd.SysProcAttr,
	})

	closeErr := null.Close()
	if err != nil {
		return nil, fmt.Errorf("start background: %w", errors.Join(err, closeErr))
	}

	child := &backgroundProcess{process: process, reaped: false, waitErr: nil}
	if closeErr != nil {
		return child, fmt.Errorf("close background output: %w", closeErr)
	}

	return child, nil
}

func (b *backgroundProcess) poll() (bool, error) {
	if b.reaped {
		return true, nil
	}

	var status syscall.WaitStatus

	pid, err := syscall.Wait4(b.process.Pid, &status, syscall.WNOHANG, nil)
	if errors.Is(err, syscall.EINTR) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("poll background: %w", err)
	}

	if pid == 0 {
		return false, nil
	}

	b.reaped = true

	b.waitErr = b.process.Release()
	if status.ExitStatus() != 0 {
		b.waitErr = errors.Join(b.waitErr, fmt.Errorf("nginx command failed: wait status %d", status))
	}

	return true, nil
}

func (b *backgroundProcess) signal(signal syscall.Signal) error {
	done, err := b.poll() // Only the runner reaps and signals, preventing reuse of a reaped PID.
	if err != nil || done {
		return err
	}

	return signalGroup(b.process.Pid, signal)
}

func signalGroup(pid int, signal syscall.Signal) error {
	err := syscall.Kill(-pid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("signal command group: %w", err)
	}

	return nil
}

// Env supplies the private install and fixture endpoints.
type Env struct{ Prefix, Cache, ArtifactDir, Mirror, DNS string }

type runner struct {
	env                                           Env
	vars                                          map[string]string
	token                                         string
	transcript                                    []string
	host, ip, port, baseline, unit, managerSocket string
	created, initialized                          bool
	nginx                                         *backgroundProcess
	original                                      []byte
	previousRules                                 map[rule]bool
}

// Run executes the selected fences against a private release install.
func Run(ctx context.Context, steps []Step, env Env) (runErr error) {
	if !filepath.IsAbs(env.Prefix) {
		return errors.New("quickstart prefix must be absolute")
	}

	if runtime.GOOS == linux {
		if err := validateManagerRuntime(os.Getenv("XDG_RUNTIME_DIR")); err != nil {
			return err
		}
	}

	r := runner{}
	r.env = env

	r.vars = map[string]string{
		"PATH": filepath.Join(env.Prefix, "bin") + ":" + os.Getenv("PATH"), "LC_ALL": "C", "NO_COLOR": "1",
	}
	if err := r.setup(ctx); err != nil {
		return err
	}

	if digest := os.Getenv("QUICKSTART_GUEST_DIGEST"); digest != "" {
		if err := r.seedRelease(
			ctx,
			os.Getenv("QUICKSTART_GUEST_TOOL"),
			os.Getenv("QUICKSTART_GUEST_LAYOUT"),
			digest,
		); err != nil {
			return err
		}
	}

	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()

		if runErr != nil {
			runErr = errors.Join(runErr, r.summarizeLogs())
		}

		cleanupErr := r.cleanup(cleanupCtx)
		if runErr != nil || cleanupErr != nil {
			runErr = errors.Join(runErr, cleanupErr, r.saveEvidence())
		}
	}()

	if err := r.requireAbsent(ctx, "need an unused, reachable real user service manager"); err != nil {
		return err
	}

	baseline, err := r.command(ctx, true, "docker", "context", "show")
	if err != nil {
		return err
	}

	r.baseline = baseline.stdout

	if runtime.GOOS == linux {
		unit := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "systemd", "user", "sbxr.service")
		if err := os.MkdirAll(filepath.Dir(unit), 0o700); err != nil { //nolint:gosec // Real user manager runtime.
			return fmt.Errorf("unit directory: %w", err)
		}

		if err := os.Symlink(filepath.Join(env.Prefix, "c", "systemd", "user", "sbxr.service"), unit); err != nil {
			return fmt.Errorf("link unit: %w", err)
		}

		r.unit = unit
	}

	for _, step := range steps {
		if step.Mode == "alternative" {
			continue
		}

		fmt.Printf("quickstart: %s\n", step.Name)

		r.transcript = append(r.transcript, "step="+step.Name)
		if err := r.step(ctx, step); err != nil {
			return fmt.Errorf("quickstart %s: %w", step.Name, err)
		}
	}

	return nil
}

func (r *runner) setup(ctx context.Context) error {
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return fmt.Errorf("generate token: %w", err)
	}

	r.token = hex.EncodeToString(secret[:])
	for key, folder := range map[string]string{
		"HOME": "h", "XDG_CONFIG_HOME": "c", "XDG_CACHE_HOME": "k",
		"XDG_RUNTIME_DIR": "r", "XDG_STATE_HOME": "s", "DOCKER_CONFIG": "d",
	} {
		path := filepath.Join(r.env.Prefix, folder)
		if err := os.Mkdir(path, 0o700); err != nil {
			return fmt.Errorf("private directory: %w", err)
		}

		r.vars[key] = path
	}

	if err := writeFile(
		filepath.Join(r.env.Prefix, "d", "config.json"),
		`{"auths":{"unused.invalid":{}}}`,
	); err != nil {
		return err
	}

	cfg := filepath.Join(r.env.Prefix, "c", "sbxr")
	if err := os.Mkdir(cfg, 0o700); err != nil {
		return fmt.Errorf("config directory: %w", err)
	}

	if err := writeFile(filepath.Join(cfg, "config.yaml"),
		fmt.Sprintf("version: 1\ndns:\n  upstreams:\n    - %q\n", r.env.DNS)); err != nil {
		return err
	}

	r.host = filepath.Join(cfg, "hosts", "dev.yaml")

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("reserve port: %w", err)
	}

	_, r.port, err = net.SplitHostPort(listener.Addr().String())

	closeErr := listener.Close()
	if err != nil || closeErr != nil {
		return fmt.Errorf("reserve port: %w", errors.Join(err, closeErr))
	}

	r.ip, _, err = net.SplitHostPort(r.env.Mirror)
	if err != nil {
		return fmt.Errorf("mirror address: %w", err)
	}

	r.vars["HELLO_IMAGE"] = r.env.Mirror + "/library/hello-world:latest"
	r.vars["NGINX_IMAGE"] = r.env.Mirror + "/library/nginx:1.28-alpine"
	r.vars["CURL_IMAGE"] = r.env.Mirror + "/curlimages/curl:8.17.0-quickstart"
	r.vars["HTTP_PORT"], r.vars["HTTPS_URL"], r.vars["CURL_CA"] = r.port, "https://"+domain+"/", "/quickstart-ca.pem"

	if runtime.GOOS == linux {
		manager := os.Getenv("XDG_RUNTIME_DIR")

		bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
		if bus == "" {
			bus = "unix:path=" + filepath.Join(manager, "bus")
		}

		r.vars["DBUS_SESSION_BUS_ADDRESS"] = bus

		r.managerSocket, err = linkSystemdSocket(r.vars["XDG_RUNTIME_DIR"], manager)
		if err != nil {
			return err
		}
	}

	return nil
}

func writeFile(path, body string) error {
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}

func (r *runner) process(args ...string) *exec.Cmd {
	path := args[0]
	if !strings.ContainsRune(path, '/') {
		path = ""

		for _, dir := range filepath.SplitList(r.vars["PATH"]) {
			candidate := filepath.Join(dir, args[0])

			info, err := os.Stat(candidate) //nolint:gosec // Harness-owned PATH and tool.
			if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
				path = candidate
				break
			}
		}
	}

	//nolint:noctx,gosec // Trusted harness tool; the owner handles cancellation through output EOF.
	cmd := exec.Command(path, args[1:]...)
	for key, value := range r.vars {
		cmd.Env = append(cmd.Env, key+"="+value)
	}

	cmd.SysProcAttr = &syscall.SysProcAttr{}
	cmd.SysProcAttr.Setpgid = true

	return cmd
}

func (r *runner) command(ctx context.Context, check bool, args ...string) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	cmd := r.process(args...)
	out, err := communicate(ctx, cmd, commandOps{
		start: (*exec.Cmd).Start, signal: signalGroup, wait4: syscall.Wait4,
	})

	out.stdout, out.stderr = normalizeNewlines(out.stdout), normalizeNewlines(out.stderr)
	if ctx.Err() != nil {
		return out, fmt.Errorf("command timeout or cancellation: %w", errors.Join(ctx.Err(), err))
	}

	if err != nil {
		return out, fmt.Errorf("run %s: %w", args[0], err)
	}

	r.transcript = append(r.transcript, fmt.Sprintf("%s: exit=%d stdout_bytes=%d stderr_bytes=%d",
		filepath.Base(args[0]), out.code, len([]rune(out.stdout)), len([]rune(out.stderr))))
	if strings.Contains(out.stdout+out.stderr, r.token) {
		return out, errors.New("credential leaked in command output")
	}

	if check && out.code != 0 {
		return out, fmt.Errorf("%s failed (%d): %s", args[0], out.code, tail(out.stderr, 2048))
	}

	return out, nil
}

type commandOps struct {
	start  func(*exec.Cmd) error
	signal func(int, syscall.Signal) error
	wait4  func(int, *syscall.WaitStatus, int, *syscall.Rusage) (int, error)
}

func communicate(ctx context.Context, cmd *exec.Cmd, ops commandOps) (out result, runErr error) {
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("command canceled: %w", err)
	}

	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return out, fmt.Errorf("stdout pipe: %w", err)
	}

	defer func() { runErr = errors.Join(runErr, closePipe(outRead), closePipe(outWrite)) }()

	errRead, errWrite, err := os.Pipe()
	if err != nil {
		return out, fmt.Errorf("stderr pipe: %w", err)
	}

	defer func() { runErr = errors.Join(runErr, closePipe(errRead), closePipe(errWrite)) }()

	cmd.Stdout, cmd.Stderr = outWrite, errWrite
	if err := ops.start(cmd); err != nil {
		return out, fmt.Errorf("start command: %w", err)
	}

	writeErr := errors.Join(closePipe(outWrite), closePipe(errWrite))

	var outBuffer, errBuffer bytes.Buffer

	drained := make(chan error, 2)

	go func() { _, err := io.Copy(&outBuffer, outRead); drained <- err }()
	go func() { _, err := io.Copy(&errBuffer, errRead); drained <- err }()

	abort := func(cause error) error {
		killErr := ops.signal(
			cmd.Process.Pid,
			syscall.SIGKILL,
		) // The leader is unreaped, so its group ID cannot be reused.

		return errors.Join(cause, killErr, closePipe(outRead), closePipe(errRead))
	}

	var drainErr error

	canceled := ctx.Done()

	if writeErr != nil {
		runErr = abort(writeErr)
		canceled = nil
	}

	for remaining := 2; remaining > 0; {
		select {
		case err := <-drained:
			if runErr == nil || !errors.Is(err, os.ErrClosed) {
				drainErr = errors.Join(drainErr, err)
			}

			remaining--
		case <-canceled:
			runErr = abort(ctx.Err())
			canceled = nil
		}
	}

	status, waitErr := waitCommand(ctx, cmd.Process.Pid, ops, runErr != nil)
	releaseErr := cmd.Process.Release()

	out = result{stdout: outBuffer.String(), stderr: errBuffer.String(), code: status.ExitStatus()}
	if status.Signaled() {
		out.code = -int(status.Signal())
	}

	return out, errors.Join(runErr, drainErr, waitErr, releaseErr)
}

func waitCommand(ctx context.Context, pid int, ops commandOps, aborted bool) (syscall.WaitStatus, error) {
	if aborted {
		return reapCommand(pid, ops)
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	var status syscall.WaitStatus
	for {
		reaped, err := ops.wait4(pid, &status, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			return status, fmt.Errorf("poll command: %w", err)
		}

		if reaped == pid {
			return status, nil
		}

		select {
		case <-ctx.Done():
			killErr := ops.signal(pid, syscall.SIGKILL) // The leader is unreaped, so its group ID cannot be reused.
			status, waitErr := reapCommand(pid, ops)

			return status, errors.Join(ctx.Err(), killErr, waitErr)
		case <-ticker.C:
		}
	}
}

func reapCommand(pid int, ops commandOps) (syscall.WaitStatus, error) {
	var status syscall.WaitStatus
	for {
		_, err := ops.wait4(pid, &status, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			return status, fmt.Errorf("reap command: %w", err)
		}

		return status, nil
	}
}

func closePipe(file *os.File) error {
	err := file.Close()
	if errors.Is(err, os.ErrClosed) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("close command pipe: %w", err)
	}

	return nil
}

func tail(text string, count int) string {
	runes := []rune(text)
	return string(runes[max(0, len(runes)-count):])
}

func normalizeNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func (r *runner) service(ctx context.Context) (result, error) {
	if runtime.GOOS == darwin {
		return r.command(ctx, false, "launchctl", "print", fmt.Sprintf("gui/%d/dev.sbxr.daemon", os.Getuid()))
	}

	return r.command(ctx, false, "systemctl", "--user", "show", "-p", "LoadState", "sbxr.service")
}

func (r *runner) requireAbsent(ctx context.Context, message string) error {
	state, err := r.service(ctx)
	if err != nil {
		return err
	}

	if runtime.GOOS == darwin {
		return require(state.code != 0 && strings.Contains(state.stderr, "Could not find service"), message)
	}

	if strings.TrimSpace(state.stdout) != "LoadState=not-found" {
		return fmt.Errorf("%s: systemctl exit=%d LoadState output=%q stderr=%q",
			message, state.code, strings.TrimSpace(state.stdout), strings.TrimSpace(tail(state.stderr, 2048)))
	}

	return nil
}

func require(ok bool, message string) error {
	if !ok {
		return errors.New(message)
	}

	return nil
}

type rule struct{ verdict, text string }

func records(data string) ([]map[string]any, error) {
	var value any

	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.UseNumber()

	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode records: %w", err)
	}

	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.Join(errors.New("unexpected trailing JSON data"), err)
	}

	var (
		out   []map[string]any
		visit func(any)
	)

	visit = func(value any) {
		switch v := value.(type) {
		case []any:
			for _, item := range v {
				visit(item)
			}
		case map[string]any:
			out = append(out, v)
			for _, item := range v {
				visit(item)
			}
		}
	}
	visit(value)

	return out, nil
}

func (r *runner) rules(ctx context.Context) (map[rule]bool, error) {
	out, err := r.command(ctx, true, "sbxr", "egress", "list", "--host", "dev", "--json")
	if err != nil {
		return nil, err
	}

	items, err := records(out.stdout)
	if err != nil {
		return nil, err
	}

	rules := make(map[rule]bool)

	for _, item := range items {
		verdict, vok := item["verdict"].(string)

		text, tok := item["rule"].(string)
		if vok && tok {
			rules[rule{verdict: verdict, text: text}] = true
		}
	}

	return rules, nil
}

func (r *runner) step(ctx context.Context, step Step) error {
	switch step.Name {
	case stepCreate:
		if err := os.MkdirAll(filepath.Dir(r.host), 0o700); err != nil {
			return fmt.Errorf("host directory: %w", err)
		}

		body := fmt.Sprintf("version: 1\nca_key_store: file\nregistry_mirrors:\n"+
			"  - http://%s\negress:\n  allow:\n    - %s/32\nports:\n  allow:\n    - %s\n", r.env.Mirror, r.ip, r.port)
		if err := writeFile(r.host, body); err != nil {
			return err
		}

		r.created = true
	case "nginx":
		return r.startNginx(ctx, step.Body)
	case stepDeny:
		if _, err := r.command(ctx, true, "docker", "--context", "sbxr-dev", "pull", r.vars["CURL_IMAGE"]); err != nil {
			return err
		}

		if _, err := r.command(ctx, true, "sbxr", "egress", "remove", r.ip+"/32"); err != nil {
			return err
		}
	case stepPreview:
		var err error

		r.original, err = os.ReadFile(r.host)
		if err != nil {
			return fmt.Errorf("read host: %w", err)
		}

		r.previousRules, err = r.rules(ctx)
		if err != nil {
			return err
		}
	case stepCredential:
		r.vars["EXAMPLE_TOKEN"] = r.token
	case stepInit:
		r.initialized = true
	}

	out, err := r.command(ctx, step.Name != stepDeny, "sh", "-eu", "-c", step.Body)
	if err != nil {
		return err
	}

	return r.checkStep(ctx, step.Name, out)
}

func (r *runner) startNginx(ctx context.Context, body string) error {
	var err error

	r.nginx, err = r.startBackground(body)
	if err != nil {
		return err
	}

	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		done, err := r.nginx.poll()
		if err != nil {
			return err
		}

		if done {
			waitErr := r.nginx.waitErr
			r.nginx = nil

			return errors.Join(errors.New("nginx did not become ready"), waitErr)
		}

		out, err := r.command(ctx, false, "curl", "-fsS", "--max-time", "1",
			"http://"+net.JoinHostPort("127.0.0.1", r.port)+"/")
		if err != nil {
			return err
		}

		if out.code == 0 && strings.Contains(out.stdout, "Welcome to nginx!") {
			return nil
		}

		if err := pause(ctx, 200*time.Millisecond); err != nil {
			return err
		}
	}

	return errors.New("nginx did not become ready")
}

func (r *runner) checkStep(ctx context.Context, name string, out result) error {
	switch name {
	case stepInit, stepCreate, stepEnvironment, stepContext:
		return r.checkStartup(ctx, name, out)
	default:
		return r.checkPolicyAndRemoval(ctx, name, out)
	}
}

func (r *runner) checkStartup(ctx context.Context, name string, out result) error {
	switch name {
	case stepInit:
		if runtime.GOOS == darwin {
			return waitLaunchd(ctx, func() (result, error) { return r.service(ctx) },
				filepath.Join(r.env.Prefix, "bin", "sbxr"), 10*time.Second)
		}

		state, err := r.command(ctx, true, "systemctl", "--user", "show",
			"-p", "ExecStart", "-p", "ActiveState", "sbxr.service")
		if err != nil {
			return err
		}

		return require(strings.Contains(state.stdout, filepath.Join(r.env.Prefix, "bin", "sbxr")) &&
			strings.Contains(state.stdout, "ActiveState=active"), "release systemd service not running")
	case stepCreate:
		if _, err := r.command(
			ctx,
			true,
			"docker",
			"--context",
			"sbxr-dev",
			"volume",
			"create",
			"release-persistence",
		); err != nil {
			return err
		}

		if _, err := r.command(ctx, true, "sbxr", "host", "stop", "dev"); err != nil {
			return err
		}

		info, err := r.command(ctx, true, "docker", "--context", "sbxr-dev", "info", "--format", "{{.ServerVersion}}")
		if err != nil {
			return err
		}

		if _, err := r.command(
			ctx,
			true,
			"docker",
			"--context",
			"sbxr-dev",
			"volume",
			"inspect",
			"release-persistence",
		); err != nil {
			return err
		}

		return require(strings.TrimSpace(info.stdout) != "", "cold docker info did not return a server version")
	case stepEnvironment, stepContext:
		if err := require(strings.Contains(out.stdout, "Hello from Docker!"), "hello-world did not run"); err != nil {
			return err
		}

		if name == stepEnvironment && !slices.Contains(strings.Split(out.stdout, "\n"), "sbxr-dev") {
			return errors.New("sbxr env did not select the dev context")
		}

		current, err := r.command(ctx, true, "docker", "context", "show")
		if err != nil {
			return err
		}

		return require(current.stdout == r.baseline, "Docker current context changed")
	}

	return nil
}

func (r *runner) checkPolicyAndRemoval(ctx context.Context, name string, out result) error {
	switch name {
	case "loopback":
		if !strings.Contains(out.stdout, "Welcome to nginx!") {
			return errors.New("second terminal did not reach nginx")
		}

		if _, err := r.command(ctx, true, "docker", "--context", "sbxr-dev", "stop", "quickstart-nginx"); err != nil {
			return err
		}

		return r.waitNginx(ctx, 15*time.Second)
	case stepDeny:
		return require(out.code > 0 && out.code < 125, "expected a failed HTTPS request, not a Docker CLI error")
	case "denied":
		items, err := records(out.stdout)
		if err != nil {
			return err
		}

		for _, item := range items {
			name, _ := item["name"].(string)
			if item["host"] == "dev" && strings.TrimRight(name, ".") == domain &&
				item["reason"] == "default_deny" && item["name_source"] == "dns" {
				return nil
			}
		}

		return errors.New("missing exact policy denial")
	case stepPreview:
		return r.checkPreview(ctx, out.stdout)
	case stepAllow:
		current, err := r.rules(ctx)
		if err != nil {
			return err
		}

		expected := maps.Clone(r.previousRules)
		added := rule{verdict: stepAllow, text: domain}
		expected[added] = true

		return require(!r.previousRules[added] && maps.Equal(current, expected),
			"allow did not add exactly one narrow effective rule")
	case "retry":
		return require(strings.TrimSpace(out.stdout) == "sbxr-e2e-https-ok", "HTTPS retry missed fixture")
	case stepCredential:
		delete(r.vars, "EXAMPLE_TOKEN")

		if !regexp.MustCompile(`\|\s*Authorization\s*\|\s*Bearer <secret>\s*\|`).MatchString(out.stdout) {
			return errors.New("cred test did not show the documented header shape")
		}

		return r.checkLogs()
	case "remove":
		r.created = false
		if _, err := os.Stat(r.host); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf(
				"host configuration survived removal: %w",
				errors.Join(err, errors.New("host still present")),
			)
		}

		contexts, err := r.command(ctx, true, "docker", "context", "ls", "--format", "{{.Name}}")
		if err != nil {
			return err
		}

		return require(
			!slices.Contains(strings.Split(contexts.stdout, "\n"), "sbxr-dev"),
			"Docker context survived removal",
		)
	}

	return nil
}

func (r *runner) checkPreview(ctx context.Context, output string) error {
	current, err := os.ReadFile(r.host)
	if err != nil {
		return fmt.Errorf("read host after preview: %w", err)
	}

	rules, err := r.rules(ctx)
	if err != nil {
		return err
	}

	unchanged, policyUnchanged := bytes.Equal(r.original, current), maps.Equal(rules, r.previousRules)
	status, _, _ := strings.Cut(output, "\n")
	exact := strings.HasPrefix(status, "Would allow rule ") && strings.Contains(status, ` rule "`+domain+`" `)

	suffixed := strings.Contains(status, ` rule "`+domain+`.`)
	if !unchanged || !policyUnchanged || !exact {
		r.transcript = append(r.transcript,
			fmt.Sprintf("preview: host_file_unchanged=%s policy_unchanged=%s "+
				"selected_is_domain=%s selected_has_domain_suffix=%s",
				pythonValue(unchanged), pythonValue(policyUnchanged), pythonValue(exact), pythonValue(suffixed)))
		if err := r.summarizeDenials(ctx); err != nil {
			return err
		}
	}

	if !unchanged || !exact {
		return errors.New("incorrect or mutating preview")
	}

	return require(policyUnchanged, "preview changed effective policy")
}

func (r *runner) summarizeDenials(ctx context.Context) error {
	out, err := r.command(ctx, false, "sbxr", "egress", "denied", "--json")
	if err != nil {
		return err
	}

	if out.stdout == "" {
		out.stdout = "[]"
	}

	items, err := records(out.stdout)
	if err != nil {
		return err
	}

	type denial struct {
		id     int64
		record map[string]any
	}

	var recent []denial

	for _, item := range items {
		id, ok := item["id"].(json.Number)
		if !ok {
			continue
		}

		number, err := id.Int64()
		if _, reason := item["reason"]; reason && err == nil {
			recent = append(recent, denial{id: number, record: item})
		}
	}

	slices.SortStableFunc(recent, func(a, b denial) int {
		if a.id < b.id {
			return -1
		}

		if a.id > b.id {
			return 1
		}

		return 0
	})

	for _, item := range recent[max(0, len(recent)-8):] {
		r.transcript = append(r.transcript, denialSummary(item.record))
	}

	return nil
}

func (r *runner) logs(visit func(string, []byte) error) (logErr error) {
	root, err := os.OpenRoot(filepath.Join(r.env.Prefix, "s"))
	if err != nil {
		return fmt.Errorf("open state directory: %w", err)
	}
	defer func() { logErr = errors.Join(logErr, root.Close()) }()

	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() || !strings.Contains(entry.Name(), ".log") {
			return nil
		}

		info, err := root.Stat(path)
		if err != nil {
			return fmt.Errorf("stat log: %w", err)
		}

		if !info.Mode().IsRegular() {
			return nil
		}

		data, err := root.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read log: %w", err)
		}

		return visit(entry.Name(), data)
	})
	if err != nil {
		return fmt.Errorf("read state logs: %w", err)
	}

	return nil
}

func (r *runner) checkLogs() error {
	audit := false

	err := r.logs(func(name string, data []byte) error {
		audit = audit || name == "audit.log"
		return require(!bytes.Contains(data, []byte(r.token)), "credential leaked in logs")
	})
	if err != nil {
		return err
	}

	return require(audit, "missing audit evidence")
}

func (r *runner) summarizeLogs() error {
	return r.logs(func(name string, data []byte) error {
		normalized := normalizeNewlines(string(data))

		lines := len(strings.Split(strings.TrimSuffix(normalized, "\n"), "\n"))
		if len(data) == 0 {
			lines = 0
		}

		r.transcript = append(r.transcript, fmt.Sprintf("%s: bytes=%d lines=%d synthetic_secret_present=%s",
			name, len(data), lines, pythonValue(bytes.Contains(data, []byte(r.token)))))

		return nil
	})
}

func (r *runner) saveEvidence() error {
	if err := os.MkdirAll(r.env.ArtifactDir, 0o700); err != nil {
		return fmt.Errorf("evidence directory: %w", err)
	}

	path := filepath.Join(r.env.ArtifactDir, fmt.Sprintf("failure-%d.log", os.Getpid()))
	if err := writeFile(path, strings.Join(r.transcript, "\n")+"\n"); err != nil {
		return err
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("evidence path: %w", err)
	}

	fmt.Fprintf(os.Stderr, "Sanitized failure log: %s\n", absolute)

	return nil
}

func (r *runner) waitNginx(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	for {
		done, err := r.nginx.poll()
		if err != nil {
			return err
		}

		if done {
			err := r.nginx.waitErr
			r.nginx = nil

			return err
		}

		if !time.Now().Before(deadline) {
			return errors.New("nginx command did not exit")
		}

		if err := pause(ctx, 10*time.Millisecond); err != nil {
			return err
		}
	}
}

func (r *runner) terminateNginx(ctx context.Context) error {
	signalErr := r.nginx.signal(syscall.SIGTERM)

	waitErr := r.waitNginx(ctx, 10*time.Second)
	if r.nginx == nil {
		return errors.Join(signalErr, waitErr)
	}

	killErr := r.nginx.signal(syscall.SIGKILL)

	return errors.Join(signalErr, waitErr, killErr, r.waitNginx(ctx, 5*time.Second))
}

func (r *runner) cleanup(ctx context.Context) error {
	var failures []error

	add := func(err error) {
		if err != nil {
			failures = append(failures, err)
		}
	}

	command := func(args ...string) { _, err := r.command(ctx, true, args...); add(err) }
	if r.nginx != nil {
		command("docker", "--context", "sbxr-dev", "stop", "quickstart-nginx")

		add(r.terminateNginx(ctx))
	}

	if r.created {
		command("sbxr", "host", "remove", "dev", "--yes")
	}

	if r.initialized {
		command("sbxr", "daemon", "uninstall", "--yes")
		add(r.requireAbsent(ctx, "user service survived uninstall"))
	}

	if r.unit != "" {
		add(os.Remove(r.unit))
		command("systemctl", "--user", "daemon-reload")
	}

	if r.managerSocket != "" {
		add(os.Remove(r.managerSocket))
	}

	add(r.checkCleanup(ctx))

	if len(failures) != 0 {
		return fmt.Errorf("quickstart cleanup failed: %w", errors.Join(failures...))
	}

	return nil
}

func (r *runner) checkCleanup(ctx context.Context) error {
	out, err := r.command(ctx, true, "ps", "-axo", "command=")
	if err != nil {
		return err
	}

	if strings.Contains(out.stdout, filepath.Join(r.env.Prefix, "bin", "sbxr")) {
		return errors.New("release process survived cleanup")
	}

	for _, tree := range []string{"h", "r"} {
		err := filepath.WalkDir(
			filepath.Join(r.env.Prefix, tree),
			func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}

				mode := entry.Type()
				if mode&os.ModeSymlink != 0 {
					info, err := os.Stat(path)
					if errors.Is(err, os.ErrNotExist) {
						return nil
					}

					if err != nil {
						return fmt.Errorf("stat private runtime link: %w", err)
					}

					mode = info.Mode()
				}

				return require(mode&os.ModeSocket == 0, "private runtime socket survived cleanup")
			},
		)
		if err != nil {
			return fmt.Errorf("check private sockets: %w", err)
		}
	}

	dialer := net.Dialer{}
	dialer.Timeout = time.Second

	conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", r.port))
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil
		}

		return fmt.Errorf("check published port: %w", err)
	}

	return errors.Join(errors.New("published port survived cleanup"), conn.Close())
}

func pythonValue(value any) string {
	if value == nil {
		return "None"
	}

	if b, ok := value.(bool); ok {
		if b {
			return "True"
		}

		return "False"
	}

	return fmt.Sprint(value)
}

func denialSummary(record map[string]any) string {
	name, _ := record["name"].(string)
	name = strings.TrimRight(name, ".")
	kind := "no-name"

	switch {
	case name == domain:
		kind = "domain"
	case strings.HasPrefix(name, domain+"."):
		kind = "domain+suffix"
	case name != "":
		kind = "other-name"
	}

	dst, _ := record["dst"].(string)

	return fmt.Sprintf("denied: id=%v name=%s reason=%s name_source=%s has_dst=%s",
		record["id"], kind, pythonValue(record["reason"]), pythonValue(record["name_source"]), pythonValue(dst != ""))
}

func waitLaunchd(ctx context.Context, service func() (result, error), binary string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)

	for {
		state, err := service()
		if err != nil {
			return err
		}

		program, running := false, false

		for line := range strings.SplitSeq(state.stdout, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "program = ") {
				if line != "program = "+binary {
					return errors.New("unexpected daemon executable")
				}

				program = true
			}

			running = running || line == "state = running"
		}

		if program && state.code == 0 && running {
			return nil
		}

		if !time.Now().Before(deadline) {
			return errors.New("release launchd service not running before deadline")
		}

		if err := pause(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("quickstart canceled: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func linkSystemdSocket(privateRuntime, managerRuntime string) (string, error) {
	link := filepath.Join(privateRuntime, "systemd", "private")
	if err := os.Mkdir(filepath.Dir(link), 0o700); err != nil {
		return "", fmt.Errorf("create socket parent: %w", err)
	}

	if err := os.Symlink(filepath.Join(managerRuntime, "systemd", "private"), link); err != nil {
		return "", fmt.Errorf("link manager socket: %w", err)
	}

	return link, nil
}
