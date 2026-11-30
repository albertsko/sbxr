package daemon

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/host/egress/intercept"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/network/flows"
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
	proxy        *intercept.Proxy
	rules        []creds.Rule
	fingerprint  string
	generation   uint64
	replace      bool
	ownedManager bool
	replaceProxy bool
}

func (update *credentialUpdate) discard() {
	if update.proxy != nil {
		_ = update.proxy.Close()
		update.proxy = nil
	}

	if update.ownedManager && update.manager != nil {
		_ = update.manager.Close()
		update.manager = nil
	}
}

func (actor *host) prepareCredentialsLocked(
	effective config.EffectiveHost,
	rebuildProxy bool,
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
		proxy:        nil,
		rules:        rules,
		fingerprint:  fingerprint,
		generation:   actor.credentialGeneration,
		replace:      actor.credentialManager == nil || fingerprint != actor.credentialFingerprint,
		ownedManager: false,
		replaceProxy: rebuildProxy || actor.interceptor == nil,
	}
	if update.replace {
		update.generation++
		update.replaceProxy = true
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

	if !update.replaceProxy {
		return update, nil
	}

	update.proxy, err = actor.newInterceptor(update.manager)
	if err != nil {
		update.discard()

		return credentialUpdate{}, err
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

func (actor *host) newInterceptor(credentialManager *creds.Manager) (*intercept.Proxy, error) {
	certificateAuthority := actor.certificateAuthority

	if certificateAuthority == nil || credentialManager == nil {
		return nil, errors.New("credential interception dependencies are unavailable")
	}

	proxy, err := intercept.New(intercept.Options{
		Leaf: certificateAuthority.Leaf,
		Resolve: func(ctx context.Context, domain string, generation uint64) (map[string]string, error) {
			return credentialManager.ResolveOrigin(ctx, domain, generation)
		},
		Dial: actor.dialIntercepted,
		UpstreamTLS: func(string) (*tls.Config, error) {
			return &tls.Config{ //nolint:exhaustruct_v5 // Only the trust roots and TLS floor differ from defaults.
				MinVersion: tls.VersionTLS12,
				RootCAs:    actor.daemon.upstreamRoots.Clone(),
			}, nil
		},
		BeginForward: actor.beginForward,
		OnEvent:      actor.auditIntercept,

		HandshakeTimeout: 0,
		HeaderTimeout:    0,
		MaxHeaderBytes:   0,
		MaxConnections:   0,
		MaxStreams:       0,
	})
	if err != nil {
		return nil, fmt.Errorf("configure credential interceptor: %w", err)
	}

	return proxy, nil
}

func (actor *host) credentialMatch(name string) (uint64, bool) {
	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.credentialManager == nil {
		return 0, false
	}

	generation, _, ok := actor.credentialManager.Match(name)

	return generation, ok
}

func (actor *host) serveIntercepted(
	ctx context.Context,
	conn net.Conn,
	flow flows.InterceptFlow,
) error {
	actor.mu.Lock()
	proxy := actor.interceptor
	caStatus := actor.caStatusLocked()
	hostID := actor.vm.HostID
	actor.mu.Unlock()

	if proxy == nil ||
		caStatus.Generation == 0 ||
		caStatus.PublishedGeneration != caStatus.Generation ||
		caStatus.Phase != caPhaseActive && caStatus.Phase != caPhaseCleanup {
		actor.auditIntercept(intercept.Event{
			HostID:           hostID,
			Domain:           flow.SNI,
			Credential:       "",
			Protocol:         "",
			Verdict:          "deny",
			Reason:           "ca_unavailable",
			Destination:      flow.Destination,
			PolicyGeneration: flow.PolicyGeneration,
			RuleGeneration:   flow.RuleGeneration,
			CAGeneration:     caStatus.Generation,
		})

		_ = conn.Close()

		return errors.New("credential interception is unavailable")
	}

	if err := proxy.Serve(ctx, conn, intercept.Flow{
		HostID:           hostID,
		SNI:              flow.SNI,
		Destination:      flow.Destination,
		PolicyGeneration: flow.PolicyGeneration,
		RuleGeneration:   flow.RuleGeneration,
		CAGeneration:     caStatus.Generation,
	}); err != nil {
		return fmt.Errorf("serve intercepted credential flow: %w", err)
	}

	return nil
}

func (actor *host) dialIntercepted(ctx context.Context, destination netip.AddrPort) (net.Conn, error) {
	actor.mu.Lock()
	network := actor.network
	actor.mu.Unlock()

	if network == nil {
		return nil, errors.New("host VM network is unavailable")
	}

	transport := "tcp6"
	if destination.Addr().Unmap().Is4() {
		transport = "tcp4"
	}

	dialer := numericDialer{endpoint: network.endpoint, dialer: net.Dialer{}}

	return dialer.DialContext(ctx, transport, destination.String())
}

func (actor *host) beginForward(
	ctx context.Context,
	flow intercept.Flow,
) (context.Context, func(), error) {
	actor.mu.Lock()
	certificateAuthority := actor.certificateAuthority
	actor.mu.Unlock()

	if certificateAuthority == nil {
		return nil, nil, errors.New("host VM CA is unavailable")
	}

	if err := certificateAuthority.Check(ctx, flow.CAGeneration); err != nil {
		actor.mu.Lock()
		actor.revokeInterceptionLocked()
		actor.mu.Unlock()

		return nil, nil, fmt.Errorf("check credential CA generation: %w", err)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.network == nil || actor.power.blocked ||
		actor.egressGen != flow.PolicyGeneration ||
		actor.credentialGeneration != flow.RuleGeneration ||
		actor.vm.CAPublishedGeneration != flow.CAGeneration {
		return nil, nil, errors.New("interception generation is stale")
	}

	policyDecision := actor.egressPolicy.Flow(policy.Flow{
		Proto:      policy.ProtoTCP,
		Dst:        flow.Destination,
		Names:      []string{flow.SNI},
		NameSource: "sni",
	})
	if policyDecision.Verdict != policy.VerdictAllow ||
		policyDecision.Generation != flow.PolicyGeneration {
		return nil, nil, errors.New("interception policy is stale")
	}

	forwardCtx, cancel := context.WithCancel(ctx)
	actor.nextForwardID++
	id := actor.nextForwardID
	actor.forwards[id] = cancel

	release := func() {
		cancel()

		actor.mu.Lock()
		delete(actor.forwards, id)
		actor.mu.Unlock()
	}

	return forwardCtx, release, nil
}

func (actor *host) revokeInterceptionLocked() {
	for id, cancel := range actor.forwards {
		cancel()
		delete(actor.forwards, id)
	}

	if actor.interceptor != nil {
		_ = actor.interceptor.Close()
		actor.interceptor = nil
	}
}
