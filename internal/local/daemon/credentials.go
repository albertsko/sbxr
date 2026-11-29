package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/local/config"
)

func newCredentialManager(hostID string) (*creds.Manager, error) {
	manager, err := creds.New(creds.Options{
		HostID:         hostID,
		MaxConcurrent:  0,
		MaxValueBytes:  0,
		ResolveTimeout: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("configure credential manager: %w", err)
	}

	return manager, nil
}

func credentialRules(configured []config.Credential) ([]creds.Rule, string, error) {
	rules := make([]creds.Rule, 0, len(configured))
	fingerprint := sha256.New()

	for _, credential := range configured {
		encoded, err := json.Marshal(credential)
		if err != nil {
			return nil, "", fmt.Errorf("fingerprint credential rule %q: %w", credential.Name, err)
		}

		revisionSum := sha256.Sum256(encoded)
		revision := hex.EncodeToString(revisionSum[:])
		_, _ = fingerprint.Write(revisionSum[:])

		source, err := credentialSource(credential.Source)
		if err != nil {
			return nil, "", fmt.Errorf("configure credential rule %q: %w", credential.Name, err)
		}

		ttl, err := parseCredentialDuration(credential.TTL, 0)
		if err != nil {
			return nil, "", fmt.Errorf("parse credential rule %q TTL: %w", credential.Name, err)
		}

		rules = append(rules, creds.Rule{
			Name:     string(credential.Name),
			Domain:   credential.Domain,
			Header:   credential.Header,
			Template: credential.Template,
			Revision: revision,
			TTL:      ttl,
			Source:   source,
		})
	}

	return rules, hex.EncodeToString(fingerprint.Sum(nil)), nil
}

func credentialSource(source config.CredentialSource) (creds.Source, error) {
	switch {
	case source.Keychain != nil:
		credentialSource, err := creds.NewKeychainSource(
			source.Keychain.Keychain,
			source.Keychain.Service,
			source.Keychain.Account,
			readPlatformCredential,
		)
		if err != nil {
			return nil, fmt.Errorf("configure keychain credential source: %w", err)
		}

		return credentialSource, nil
	case source.Command != nil:
		timeout, err := parseCredentialDuration(source.Command.Timeout, 0)
		if err != nil {
			return nil, fmt.Errorf("parse command credential timeout: %w", err)
		}

		credentialSource, err := creds.NewCommandSource(slices.Clone(source.Command.Argv), timeout)
		if err != nil {
			return nil, fmt.Errorf("configure command credential source: %w", err)
		}

		return credentialSource, nil
	case source.File != nil:
		credentialSource, err := creds.NewFileSource(source.File.Path)
		if err != nil {
			return nil, fmt.Errorf("configure file credential source: %w", err)
		}

		return credentialSource, nil
	default:
		return nil, errors.New("credential source is missing")
	}
}

func parseCredentialDuration(value *config.Duration, fallback time.Duration) (time.Duration, error) {
	if value == nil {
		return fallback, nil
	}

	parsed, err := time.ParseDuration(string(*value))
	if err != nil {
		return 0, fmt.Errorf("parse duration: %w", err)
	}

	return parsed, nil
}

type credentialUpdate struct {
	manager      *creds.Manager
	rules        []creds.Rule
	fingerprint  string
	generation   uint64
	replace      bool
	ownedManager bool
}

func (update *credentialUpdate) discard() {
	if update.ownedManager && update.manager != nil {
		_ = update.manager.Close()
		update.manager = nil
	}
}

func (actor *host) prepareCredentialsLocked(
	effective config.EffectiveHost,
) (credentialUpdate, error) {
	if actor.vm.HostID == "" {
		return credentialUpdate{}, nil
	}

	rules, fingerprint, err := credentialRules(effective.Credentials.Value)
	if err != nil {
		return credentialUpdate{}, err
	}

	update := credentialUpdate{
		manager:      actor.credentialManager,
		rules:        rules,
		fingerprint:  fingerprint,
		generation:   actor.credentialGeneration,
		replace:      actor.credentialManager == nil || fingerprint != actor.credentialFingerprint,
		ownedManager: false,
	}
	if update.replace {
		update.generation++
	}

	if update.manager == nil {
		update.manager, err = newCredentialManager(actor.vm.HostID)
		if err != nil {
			return credentialUpdate{}, err
		}

		update.ownedManager = true
		if err := update.manager.Replace(update.generation, rules); err != nil {
			update.discard()

			return credentialUpdate{}, fmt.Errorf("prepare credential rules: %w", err)
		}
	} else if update.replace {
		validator, validateErr := newCredentialManager(actor.vm.HostID)
		if validateErr != nil {
			return credentialUpdate{}, validateErr
		}

		validateErr = validator.Replace(update.generation, rules)

		closeErr := validator.Close()
		if validateErr != nil {
			return credentialUpdate{}, errors.Join(
				fmt.Errorf("prepare credential rules: %w", validateErr),
				closeErr,
			)
		}

		if closeErr != nil {
			return credentialUpdate{}, fmt.Errorf("close credential rule validator: %w", closeErr)
		}
	}

	return update, nil
}

func credentialDomains(effective *config.EffectiveHost) []string {
	if effective == nil {
		return nil
	}

	names := make([]string, 0, len(effective.Credentials.Value))
	for _, credential := range effective.Credentials.Value {
		names = append(names, credential.Domain)
	}

	return names
}
