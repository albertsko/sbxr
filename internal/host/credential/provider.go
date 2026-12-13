package credential

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/albertsko/sbxr/internal/host/config"
)

const (
	placeholder = "{secret}"
	maxValue    = 16 << 10
)

var (
	envName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	fieldName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	controls  = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

func validate(grant config.Credential) error {
	if !fieldName.MatchString(grant.Header) {
		return errors.New("invalid credential header name")
	}

	switch strings.ToLower(grant.Header) {
	case "host", "content-length", "connection", "transfer-encoding", "upgrade", "te", "trailer", "proxy-authorization", "proxy-connection", "keep-alive":
		return errors.New("cannot use a routing or transport header for credentials")
	}

	if strings.Count(grant.Template, placeholder) != 1 || !validValue(grant.Template) {
		return errors.New("expected a single-line header template containing one {secret}")
	}

	if len(grant.Command) == 0 && !envName.MatchString(grant.Env) {
		return errors.New("expected an environment variable name")
	}

	if len(grant.Command) > 0 && !filepath.IsAbs(grant.Command[0]) {
		return errors.New("expected an absolute provider executable path")
	}

	for _, arg := range grant.Command {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return errors.New("invalid credential command argument")
		}
	}

	return nil
}

func validValue(value string) bool {
	return len(value) <= maxValue && strings.TrimSpace(value) != "" && utf8.ValidString(value) && !controls.MatchString(value)
}

// Bind captured values to the original destination even if approvals change during start.
func captureKey(name string, grant config.Credential) string {
	return strings.Join([]string{name, grant.Host, grant.Env, grant.Header, grant.Template}, "\x00")
}

// Capture runs in the manual start caller. Transfer the result privately to the owner.
func Capture(store config.Store, name string) (map[string]string, error) {
	grants, err := store.ApprovedCredentials(name)
	if err != nil {
		return nil, fmt.Errorf("capture credentials: %w", err)
	}

	values := make(map[string]string)

	for _, grant := range grants {
		if grant.Env == "" {
			continue
		}

		value := os.Getenv(grant.Env)
		if !validValue(value) {
			return nil, fmt.Errorf("set a nonempty single-line value for %s before starting", grant.Env)
		}

		values[captureKey(name, grant)] = value
	}

	return values, nil
}

type Resolver struct {
	grants map[string]config.Credential
	values map[string]string
}

// New loads approvals while the owner holds the VM lock. Pass nil for login starts.
func New(store config.Store, name string, env map[string]string) (*Resolver, error) {
	grants, err := store.ApprovedCredentials(name)
	if err != nil {
		return nil, fmt.Errorf("load credentials: %w", err)
	}

	r := &Resolver{grants: make(map[string]config.Credential), values: make(map[string]string)}
	for _, grant := range grants {
		if err := validate(grant); err != nil {
			return nil, err
		}

		r.grants[grant.Host] = grant
		if grant.Env == "" {
			continue
		}

		value := env[captureKey(name, grant)]
		if !validValue(value) {
			return nil, errors.New("missing or invalid start credential: retry manual start")
		}

		r.values[grant.Host] = value
	}

	return r, nil
}

func (r *Resolver) Has(host string) bool {
	_, ok := r.grants[host]

	return ok
}

// Resolve returns a fresh header only for the exact approved host. The caller must
// verify the request destination, DNS grant and upstream TLS before injecting it.
func (r *Resolver) Resolve(ctx context.Context, host string) (string, string, error) {
	grant, ok := r.grants[host]
	if !ok {
		return "", "", errors.New("no credential approved for this host")
	}

	if ctx.Err() != nil {
		return "", "", errors.New("credential request canceled")
	}

	value := r.values[host]

	if len(grant.Command) > 0 {
		var err error

		value, err = runCommand(ctx, grant.Command)
		if err != nil {
			return "", "", err
		}
	}

	header := strings.Replace(grant.Template, placeholder, value, 1)
	if !validValue(header) {
		return "", "", errors.New("invalid credential header value")
	}

	return grant.Header, header, nil
}

type output struct{ strings.Builder }

func (o *output) Write(p []byte) (int, error) {
	if len(p) > maxValue-o.Len() {
		return 0, errors.New("credential output too long")
	}

	n, _ := o.Builder.Write(p)

	return n, nil
}

func runCommand(ctx context.Context, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var stdout output

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // Only locally approved argv, never guest data.
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	cmd.SysProcAttr.Setsid = true
	cmd.Stdout = &stdout
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil || ctx.Err() != nil {
		return "", errors.New("credential command failed or timed out")
	}

	value := strings.TrimSuffix(strings.TrimSuffix(stdout.String(), "\n"), "\r")
	if !validValue(value) {
		return "", errors.New("expected a single nonempty line from credential command")
	}

	return value, nil
}
