package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/albertsko/sbxr/internal/host/secrets"
	"github.com/albertsko/sbxr/internal/local/paths"
	"github.com/spf13/cobra"
)

func secretCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{
		Use:   "secret",
		Short: "Manage host secrets",
		Long: "Manage host secrets. On macOS, a crash after a Keychain mutation " +
			"can leave the names index out of date. " +
			"Retry set or rm with the same name to repair the index.",
	}
	command.AddCommand(secretSetCommand(), secretListCommand(), secretRemoveCommand())

	return command
}

func secretSetCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	return &cobra.Command{
		Use: "set NAME", Short: "Store a secret from standard input", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			value, err := readSecretInput(command.InOrStdin())
			if err != nil {
				return err
			}

			store, err := openCommandSecrets(command)
			if err != nil {
				return err
			}

			defer func() { _ = store.Close() }()

			return store.Set(command.Context(), args[0], value)
		},
	}
}

func secretRemoveCommand() *cobra.Command {
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	return &cobra.Command{
		Use: "rm NAME", Short: "Remove a stored secret", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			store, err := openCommandSecrets(command)
			if err != nil {
				return err
			}
			defer func() { _ = store.Close() }()

			return store.Remove(command.Context(), args[0])
		},
	}
}

func secretListCommand() *cobra.Command {
	var asJSON bool
	//nolint:exhaustruct_v5 // Cobra commands set only supported behavior.
	command := &cobra.Command{Use: "ls", Short: "List stored secret names", Args: cobra.NoArgs}
	command.Flags().BoolVar(&asJSON, "json", false, "Print a JSON array")
	command.RunE = func(command *cobra.Command, _ []string) error {
		store, err := openCommandSecrets(command)
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()

		names, err := store.Names(command.Context())
		if err != nil {
			return fmt.Errorf("list secrets: %w", err)
		}

		if asJSON {
			if err := json.MarshalWrite(command.OutOrStdout(), names); err != nil {
				return errors.New("write secret names failed")
			}

			_, err := fmt.Fprintln(command.OutOrStdout())
			if err != nil {
				return errors.New("write secret names failed")
			}

			return nil
		}

		for _, name := range names {
			if _, err := fmt.Fprintln(command.OutOrStdout(), name); err != nil {
				return errors.New("write secret names failed")
			}
		}

		return nil
	}

	return command
}

func openCommandSecrets(command *cobra.Command) (*secrets.Store, error) {
	state, err := paths.StateDir()
	if err != nil {
		return nil, fmt.Errorf("resolve secret state: %w", err)
	}

	store, err := secrets.Open(command.Context(), state)
	if err != nil {
		return nil, fmt.Errorf("open secrets: %w", err)
	}

	return store, nil
}

func readSecretInput(reader io.Reader) ([]byte, error) {
	// Two extra bytes allow one CRLF, and the final byte detects an oversized stream.
	value, err := io.ReadAll(io.LimitReader(reader, 16384+3))
	if err != nil {
		return nil, errors.New("read secret from standard input failed")
	}

	if bytes.HasSuffix(value, []byte("\r\n")) {
		value = value[:len(value)-2]
	} else {
		value = bytes.TrimSuffix(value, []byte("\n"))
	}

	return validateSecretInput(value)
}

func validateSecretInput(value []byte) ([]byte, error) {
	if len(value) == 0 || len(value) > 16384 {
		return nil, errors.New("secret value must contain 1-16384 bytes without control bytes")
	}

	for _, b := range value {
		if b < 0x20 || b == 0x7f {
			return nil, errors.New("secret value must contain 1-16384 bytes without control bytes")
		}
	}

	return value, nil
}
