package logging_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/albertsko/sbxr/internal/logging"
)

const (
	secretValue = "ghp_do-not-log-me"
	keyToken    = "token"
	keyGroup    = "request"
	msgTest     = "test record"
)

type handlerKind struct {
	name string
	new  func(io.Writer) slog.Handler
}

var handlerKinds = []handlerKind{
	{name: "text", new: func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
	{name: "json", new: func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
}

// newLogger writes to a buffer for checks and to t.Output for failure logs.
func newLogger(t *testing.T, kind handlerKind) (*slog.Logger, *bytes.Buffer) {
	t.Helper()

	var buf bytes.Buffer

	return slog.New(kind.new(io.MultiWriter(&buf, t.Output()))), &buf
}

func TestSecretIsRedactedInLogs(t *testing.T) {
	t.Parallel()

	secret := logging.Secret(secretValue)
	shapes := []struct {
		name string
		log  func(*slog.Logger)
	}{
		{name: "key value", log: func(l *slog.Logger) { l.Info(msgTest, keyToken, secret) }},
		{name: "attr", log: func(l *slog.Logger) { l.Info(msgTest, slog.Any(keyToken, secret)) }},
		{name: "group", log: func(l *slog.Logger) { l.Info(msgTest, slog.Group(keyGroup, keyToken, secret)) }},
		{name: "with", log: func(l *slog.Logger) { l.With(keyToken, secret).Info(msgTest) }},
		{name: "with group", log: func(l *slog.Logger) { l.WithGroup(keyGroup).With(keyToken, secret).Info(msgTest) }},
		{name: "host logger", log: func(l *slog.Logger) { logging.ForHost(l, "dev").Info(msgTest, keyToken, secret) }},
	}

	for _, kind := range handlerKinds {
		for _, shape := range shapes {
			t.Run(kind.name+"/"+shape.name, func(t *testing.T) {
				t.Parallel()

				logger, buf := newLogger(t, kind)
				shape.log(logger)

				out := buf.String()
				if strings.Contains(out, secretValue) {
					t.Fatalf("log output contains the secret value: %s", out)
				}

				if !strings.Contains(out, logging.Redacted) {
					t.Fatalf("log output lacks %s: %s", logging.Redacted, out)
				}
			})
		}
	}
}

func TestSecretIsRedactedInFormatting(t *testing.T) {
	t.Parallel()

	secret := logging.Secret(secretValue)

	encoded, err := json.Marshal(struct{ Token logging.Secret }{Token: secret})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", secret),
		"%q":   fmt.Sprintf("%q", secret),
		"%+v":  fmt.Sprintf("%+v", struct{ Token logging.Secret }{Token: secret}),
		"%#v":  fmt.Sprintf("%#v", secret),
		"%x":   fmt.Sprintf("%x", secret),
		"json": string(encoded),
	}

	for name, out := range outputs {
		if strings.Contains(out, secretValue) {
			t.Errorf("%s output contains the secret value: %s", name, out)
		}
	}

	if string(secret) != secretValue {
		t.Errorf("string(secret) = %q, want the real value", string(secret))
	}
}

type hostName string

func TestForHostAddsHostName(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	base := slog.New(slog.NewJSONHandler(io.MultiWriter(&buf, t.Output()), nil))

	logging.ForHost(base, hostName("dev")).Info(msgTest)
	logging.ForHost(base, "work").Info(msgTest)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2: %q", len(lines), lines)
	}

	for i, want := range []string{"dev", "work"} {
		var record map[string]any

		err := json.Unmarshal([]byte(lines[i]), &record)
		if err != nil {
			t.Fatalf("decode line %d: %v", i, err)
		}

		if record[logging.KeyHost] != want {
			t.Errorf("line %d: %s = %v, want %q", i, logging.KeyHost, record[logging.KeyHost], want)
		}
	}
}

func TestErrUsesErrorKey(t *testing.T) {
	t.Parallel()

	for _, kind := range handlerKinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()

			logger, buf := newLogger(t, kind)
			logger.Info(msgTest, logging.Err(errors.New("disk full")))

			out := buf.String()
			if !strings.Contains(out, logging.KeyError) || !strings.Contains(out, "disk full") {
				t.Fatalf("log output lacks the error attribute: %s", out)
			}
		})
	}
}
