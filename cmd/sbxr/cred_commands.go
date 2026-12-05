package main

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	credentialListTableHeaders = "NAME,DOMAIN,HEADER,SOURCE,REFERENCE,TTL"
	credentialSourceKeychain   = "keychain"
	credentialSourceCommand    = "command"
	credentialSourceFile       = "file"
)

type credentialAddOptions struct {
	host            string
	domain          string
	header          string
	template        string
	ttl             string
	source          string
	keychain        string
	keychainService string
	keychainAccount string
	commandArgv     []string
	commandTimeout  string
	file            string
	dryRun          bool
}

type credentialRemoveOptions struct {
	host   string
	dryRun bool
}

func newCredCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "cred",
		Short: "Manage HTTP credential injection rules",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newCredAddCommand(deps, flags),
		newCredListCommand(deps, flags),
		newCredRemoveCommand(deps, flags),
		newCredTestCommand(deps, flags),
	)

	return command
}

func newCredAddCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	options := credentialAddOptions{}

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "add <name>",
		Short: "Add one credential rule without storing its secret",
		Args:  exactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, options.host, nil)
			if err != nil {
				return err
			}

			rule, err := options.rule(args[0])
			if err != nil {
				return usageError(err.Error())
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CredAddResult
			if err := client.Call(
				command.Context(),
				api.MethodCredAdd,
				api.CredAddRequest{
					Host:   string(host),
					Rule:   rule,
					DryRun: options.dryRun,
				},
				&result,
			); err != nil {
				return fmt.Errorf("add credential %q for host %s: %w", rule.Name, host, err)
			}

			if err := renderCredentialMutation(
				deps,
				flags,
				options.dryRun,
				result,
				result.Host,
				result.Rule.Name,
				result.Changed,
				result.Diff,
				"Added",
				"add",
			); err != nil {
				return err
			}

			return renderKeychainVerification(deps, flags, result.Verification)
		},
	}
	command.Flags().StringVar(&options.host, "host", "", "host VM name (defaults to default_host)")
	command.Flags().StringVar(&options.domain, "domain", "", "exact HTTPS origin domain")
	command.Flags().StringVar(&options.header, "header", "", "HTTP request header to inject")
	command.Flags().
		StringVar(
			&options.template,
			"template",
			"",
			"header template containing {secret} once, such as 'Bearer {secret}'",
		)
	command.Flags().StringVar(&options.ttl, "ttl", "", "cache duration; 0 disables caching")
	command.Flags().StringVar(&options.source, "source", "", "source kind: keychain, command, or file")
	command.Flags().StringVar(&options.keychain, "keychain", "", "absolute macOS legacy keychain path")
	command.Flags().StringVar(&options.keychainService, "keychain-service", "", "keychain item service")
	command.Flags().StringVar(&options.keychainAccount, "keychain-account", "", "keychain item account")
	command.Flags().StringArrayVar(
		&options.commandArgv,
		"command-arg",
		nil,
		"command argv element; repeat for each element",
	)
	command.Flags().StringVar(&options.commandTimeout, "command-timeout", "", "command source timeout")
	command.Flags().StringVar(&options.file, "file", "", "mode-0600 credential file")
	command.Flags().BoolVar(&options.dryRun, "dry-run", false, "show the canonical config diff without writing")

	return command
}

func (options credentialAddOptions) rule(name string) (api.CredentialRule, error) {
	// The daemon checks this too; checking here also covers an older daemon still running after an upgrade.
	if config.HasBracedSecret(options.template) {
		return api.CredentialRule{}, errors.New("--template " + config.BracedSecretMessage)
	}

	if options.commandTimeout != "" && len(options.commandArgv) == 0 {
		return api.CredentialRule{}, errors.New("--command-timeout requires --command-arg")
	}

	sourceCount := 0
	if options.keychainService != "" || options.keychainAccount != "" {
		sourceCount++
	}

	if len(options.commandArgv) != 0 {
		sourceCount++
	}

	if options.file != "" {
		sourceCount++
	}

	if sourceCount != 1 {
		return api.CredentialRule{}, fmt.Errorf(
			"select exactly one source: keychain, command, or file",
		)
	}

	selectedSource := ""

	source := api.CredentialRef{}

	switch {
	case options.keychainService != "" || options.keychainAccount != "":
		selectedSource = credentialSourceKeychain

		if options.keychainService == "" || options.keychainAccount == "" {
			return api.CredentialRule{}, fmt.Errorf(
				"keychain sources need both --keychain-service and --keychain-account",
			)
		}

		keychain := options.keychain
		if runtime.GOOS == "darwin" {
			if keychain == "" || !filepath.IsAbs(keychain) {
				return api.CredentialRule{}, errors.New(
					"macOS keychain sources need --keychain with an absolute legacy keychain path",
				)
			}

			keychain = filepath.Clean(keychain)
		}

		source = api.CredentialRef{
			Kind:     credentialSourceKeychain,
			Keychain: keychain,
			Service:  options.keychainService,
			Account:  options.keychainAccount,
			Path:     "",
			Argv:     nil,
			Timeout:  "",
		}
	case len(options.commandArgv) != 0:
		selectedSource = credentialSourceCommand

		executable, err := resolveCredentialExecutable(options.commandArgv[0])
		if err != nil {
			return api.CredentialRule{}, err
		}

		source = api.CredentialRef{
			Kind:     credentialSourceCommand,
			Keychain: "",
			Service:  "",
			Account:  "",
			Path:     "",
			Argv:     append([]string{executable}, options.commandArgv[1:]...),
			Timeout:  options.commandTimeout,
		}
	case options.file != "":
		selectedSource = credentialSourceFile

		path, err := filepath.Abs(options.file)
		if err != nil {
			return api.CredentialRule{}, fmt.Errorf(
				"resolve credential file path %q: %w",
				options.file,
				err,
			)
		}

		source = api.CredentialRef{
			Kind:     credentialSourceFile,
			Keychain: "",
			Service:  "",
			Account:  "",
			Path:     path,
			Argv:     nil,
			Timeout:  "",
		}
	}

	if options.keychain != "" && selectedSource != credentialSourceKeychain {
		return api.CredentialRule{}, errors.New("--keychain requires a keychain source")
	}

	if options.source != "" && options.source != selectedSource {
		return api.CredentialRule{}, fmt.Errorf(
			"--source %s does not match the selected %s source",
			options.source,
			selectedSource,
		)
	}

	var ttl *string
	if options.ttl != "" {
		ttl = new(options.ttl)
	}

	return api.CredentialRule{
		Name:     name,
		Domain:   options.domain,
		Header:   options.header,
		Template: options.template,
		Source:   source,
		TTL:      ttl,
	}, nil
}

func renderKeychainVerification(
	deps *commandDeps,
	flags *globalFlags,
	verification *api.CredentialVerification,
) error {
	if verification == nil || flags.json {
		return nil
	}

	return renderData(deps, flags, verification, func(display localcli.Renderer) error {
		if verification.Helper != nil {
			if err := display.Line("Keychain helper: " + verification.Helper.Path); err != nil {
				return fmt.Errorf("write keychain helper path: %w", err)
			}
		}

		if verification.Notice != "" {
			if err := display.Line(verification.Notice); err != nil {
				return fmt.Errorf("write keychain enrollment notice: %w", err)
			}
		}

		if verification.Verified {
			return display.Line("Saved and verified.")
		}

		message := "Saved, not verified"
		if verification.Reason != "" {
			message += " (" + verification.Reason + ")"
		}

		if verification.Message != "" {
			message += ": " + verification.Message
		}

		return display.Line(message)
	})
}

func resolveCredentialExecutable(value string) (string, error) {
	path, err := exec.LookPath(value)
	if err != nil {
		return "", fmt.Errorf("resolve credential command %q: %w", value, err)
	}

	path, err = filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("make credential command %q absolute: %w", value, err)
	}

	return filepath.Clean(path), nil
}

func newCredListCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   listCommandUse,
		Short: "List credential references without resolving secrets",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			host, err := resolveHostName(command.Context(), deps, hostFlag, nil)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CredListResult
			if err := client.Call(
				command.Context(),
				api.MethodCredList,
				api.CredListRequest{Host: string(host)},
				&result,
			); err != nil {
				return fmt.Errorf("list credentials for host %s: %w", host, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(
					strings.Split(credentialListTableHeaders, ","),
					credentialRows(result.Rules),
				)
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func newCredRemoveCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	options := credentialRemoveOptions{}

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "remove <name>",
		Short: "Remove one credential rule",
		Args:  exactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, options.host, nil)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CredRemoveResult
			if err := client.Call(
				command.Context(),
				api.MethodCredRemove,
				api.CredRemoveRequest{
					Host:   string(host),
					Name:   args[0],
					DryRun: options.dryRun,
				},
				&result,
			); err != nil {
				return fmt.Errorf("remove credential %q for host %s: %w", args[0], host, err)
			}

			return renderCredentialMutation(
				deps,
				flags,
				options.dryRun,
				result,
				result.Host,
				result.Name,
				result.Changed,
				result.Diff,
				"Removed",
				"remove",
			)
		},
	}
	command.Flags().StringVar(&options.host, "host", "", "host VM name (defaults to default_host)")
	command.Flags().BoolVar(&options.dryRun, "dry-run", false, "show the canonical config diff without writing")

	return command
}

func newCredTestCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "test <name>",
		Short: "Resolve one credential without printing or caching its value",
		Args:  exactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, hostFlag, nil)
			if err != nil {
				return err
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.CredTestResult
			if err := client.Call(
				command.Context(),
				api.MethodCredTest,
				api.CredTestRequest{Host: string(host), Name: args[0]},
				&result,
			); err != nil {
				return fmt.Errorf("test credential %q for host %s: %w", args[0], host, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(
					[]string{statusHeader, "SOURCE", "HEADER", "VALUE"},
					[][]string{{strconv.FormatBool(result.Success), result.Source, result.Header, result.Shape}},
				)
			})
		},
	}
	command.Flags().StringVar(&hostFlag, "host", "", "host VM name (defaults to default_host)")

	return command
}

func renderCredentialMutation(
	deps *commandDeps,
	flags *globalFlags,
	dryRun bool,
	result any,
	host, name string,
	changed bool,
	diff, completed, action string,
) error {
	return renderData(deps, flags, result, func(display localcli.Renderer) error {
		status := completed + " credential " + strconv.Quote(name) + " for host " + host

		switch {
		case dryRun && changed:
			status = "Would " + action + " credential " + strconv.Quote(name) + " for host " + host
		case !changed:
			status = "No change: credential " + strconv.Quote(name) + " for host " + host
		}

		if err := display.Line(status); err != nil {
			return fmt.Errorf("write credential mutation status: %w", err)
		}

		if diff == "" {
			return nil
		}

		if _, err := fmt.Fprint(deps.output, diff); err != nil {
			return fmt.Errorf("write credential config diff: %w", err)
		}

		if !strings.HasSuffix(diff, "\n") {
			if _, err := fmt.Fprintln(deps.output); err != nil {
				return fmt.Errorf("finish credential config diff: %w", err)
			}
		}

		return nil
	})
}

func credentialRows(rules []api.CredentialRule) [][]string {
	rows := make([][]string, len(rules))
	for index, rule := range rules {
		ttl := ""
		if rule.TTL != nil {
			ttl = *rule.TTL
		}

		rows[index] = []string{
			rule.Name,
			rule.Domain,
			rule.Header,
			rule.Source.Kind,
			credentialReference(rule.Source),
			ttl,
		}
	}

	return rows
}

func credentialReference(reference api.CredentialRef) string {
	switch reference.Kind {
	case credentialSourceKeychain:
		if reference.Keychain == "" {
			return reference.Service + "/" + reference.Account
		}

		return reference.Keychain + ":" + reference.Service + "/" + reference.Account
	case credentialSourceCommand:
		return strings.Join(reference.Argv, " ")
	case credentialSourceFile:
		return reference.Path
	default:
		return ""
	}
}
