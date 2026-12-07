package main

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/albertsko/sbxr/internal/vm"
	"github.com/spf13/cobra"
)

func credentialCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "cred", Short: "Manage VM credential rules"}
	command.AddCommand(credentialAddCommand(), credentialListCommand(), credentialRemoveCommand())

	return command
}

func credentialAddCommand() *cobra.Command {
	var rule vm.Credential
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "add NAME", Short: "Add a credential rule to a stopped VM", Args: cobra.ExactArgs(1)}
	command.Flags().StringVar(&rule.Host, "host", "", "Exact lowercase DNS host")
	command.Flags().StringVar(&rule.Secret, "secret", "", "Stored secret name")
	command.Flags().StringVar(&rule.Header, "header", "Authorization", "HTTP header name")
	command.Flags().StringVar(&rule.Template, "template", "Bearer {secret}", "Header template containing {secret} once")
	command.RunE = func(_ *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return err
		}

		return store.AddCredential(args[0], rule)
	}

	return command
}

func credentialRemoveCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	return &cobra.Command{
		Use: "rm NAME HOST", Short: "Remove a credential rule from a stopped VM", Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			store, err := commandStore()
			if err != nil {
				return err
			}

			return store.RemoveCredential(args[0], args[1])
		},
	}
}

func credentialListCommand() *cobra.Command {
	var asJSON bool
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "ls NAME", Short: "List stored credential rules", Args: cobra.ExactArgs(1)}
	command.Flags().BoolVar(&asJSON, "json", false, "Print a JSON array")
	command.RunE = func(command *cobra.Command, args []string) error {
		store, err := commandStore()
		if err != nil {
			return err
		}

		config, err := store.Read(args[0])
		if err != nil {
			return fmt.Errorf("read credential rules: %w", err)
		}

		rules := make([]vm.Credential, 0, len(config.Credentials))
		for _, rule := range config.Credentials {
			normalized, err := rule.Normalized()
			if err != nil {
				return fmt.Errorf("normalize credential rule: %w", err)
			}

			rules = append(rules, normalized)
		}

		slices.SortFunc(rules, func(a, b vm.Credential) int { return strings.Compare(a.Host, b.Host) })

		if asJSON {
			if err := json.MarshalWrite(command.OutOrStdout(), rules); err != nil {
				return fmt.Errorf("write credential list: %w", err)
			}

			if _, err := fmt.Fprintln(command.OutOrStdout()); err != nil {
				return fmt.Errorf("write credential list: %w", err)
			}

			return nil
		}

		writer := tabwriter.NewWriter(command.OutOrStdout(), 0, 4, 2, ' ', 0)

		_, _ = fmt.Fprintln(writer, "HOST\tHEADER\tTEMPLATE\tSECRET")
		for _, rule := range rules {
			_, _ = fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", rule.Host, rule.Header, rule.Template, rule.Secret)
		}

		if err := writer.Flush(); err != nil {
			return fmt.Errorf("write credential list: %w", err)
		}

		return nil
	}

	return command
}
