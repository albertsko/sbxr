// Package credential manages local approvals and resolves host-only HTTPS credentials.
package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"

	"github.com/google/shlex"
	"github.com/spf13/pflag"

	"github.com/albertsko/sbxr/internal/host/config"
)

func Run(ctx context.Context, store config.Store, args []string, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("credential operation: %w", err)
	}

	if len(args) == 0 {
		return errors.New("usage: sbxr cred add|ls|rm")
	}

	flags := pflag.NewFlagSet("cred", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)

	switch args[0] {
	case "add":
		return add(store, flags, args[1:])
	case "ls":
		asJSON := flags.Bool("json", false, "")
		if flags.Parse(args[1:]) != nil || flags.NArg() > 1 {
			return errors.New("usage: sbxr cred ls [NAME] [--json]")
		}

		return list(store, flags.Arg(0), *asJSON, out)
	case "rm":
		if flags.Parse(args[1:]) != nil || flags.NArg() < 1 || flags.NArg() > 2 {
			return errors.New("usage: sbxr cred rm [NAME] HOST")
		}

		var vm string
		if flags.NArg() == 2 {
			vm = flags.Arg(0)
		}

		var grant config.Credential

		grant.Host = flags.Arg(flags.NArg() - 1)

		return edit(store, vm, grant, true)
	default:
		return errors.New("usage: sbxr cred add|ls|rm")
	}
}

func add(store config.Store, flags *pflag.FlagSet, args []string) error {
	var grant config.Credential
	flags.StringVar(&grant.Host, "host", "", "")
	flags.StringVar(&grant.Env, "env", "", "")
	flags.StringVar(&grant.Header, "header", "Authorization", "")
	flags.StringVar(&grant.Template, "template", "Bearer {secret}", "")
	command := flags.String("command", "", "")

	if flags.Parse(args) != nil || flags.NArg() > 1 || grant.Host == "" ||
		flags.Changed("env") == flags.Changed("command") {
		return errors.New("usage: sbxr cred add [NAME] --host HOST (--env VAR | --command COMMAND) [--header FIELD] [--template VALUE]")
	}

	if flags.Changed("command") {
		argv, err := parseCommand(*command)
		if err != nil {
			return err
		}

		grant.Command = argv
	}

	if err := validate(grant); err != nil {
		return err
	}

	return edit(store, flags.Arg(0), grant, false)
}

func edit(store config.Store, vm string, grant config.Credential, remove bool) error {
	name, err := store.Resolve(vm)
	if err != nil {
		return fmt.Errorf("select VM: %w", err)
	}

	if err := store.EditCredential(name, grant, remove); err != nil {
		return fmt.Errorf("edit credentials: %w", err)
	}

	return nil
}

func parseCommand(command string) ([]string, error) {
	argv, err := shlex.Split(command)
	if err != nil || len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("expected an executable and optional quoted arguments")
	}

	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, errors.New("cannot find credential executable: check PATH or use an absolute path")
	}

	argv[0], err = filepath.Abs(path)
	if err != nil {
		return nil, errors.New("cannot resolve credential executable")
	}

	return argv, nil
}

func list(store config.Store, vm string, asJSON bool, out io.Writer) error {
	name, err := store.Resolve(vm)
	if err != nil {
		return fmt.Errorf("select VM: %w", err)
	}

	grants, err := store.ApprovedCredentials(name)
	if err != nil {
		return fmt.Errorf("list credentials: %w", err)
	}

	if asJSON {
		if err := json.NewEncoder(out).Encode(grants); err != nil {
			return fmt.Errorf("write credential list: %w", err)
		}

		return nil
	}

	for _, grant := range grants {
		provider := "command"
		if grant.Env != "" {
			provider = "env"
		}

		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", grant.Host, provider, grant.Header); err != nil {
			return fmt.Errorf("write credential list: %w", err)
		}
	}

	return nil
}
