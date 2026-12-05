package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/creds"
	"github.com/albertsko/sbxr/internal/host/guestclient"
	"github.com/albertsko/sbxr/internal/host/roots"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/logging"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const credentialReasonUnavailable = "unavailable"

const liveRPCAdmissionTimeout = 5 * time.Second

func (daemon *Daemon) listCredentials(hostName string) (api.CredListResult, error) {
	actor, ok := daemon.host(hostName)
	if !ok {
		return api.CredListResult{}, fmt.Errorf("%w: host VM %q", errNotFound, hostName)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.effective == nil {
		return api.CredListResult{}, fmt.Errorf(
			"host VM %q has no valid effective config: %s",
			hostName,
			actor.configError,
		)
	}

	rules := make([]api.CredentialRule, 0, len(actor.effective.Credentials.Value))
	for _, credential := range actor.effective.Credentials.Value {
		rules = append(rules, apiCredentialRule(credential))
	}

	return api.CredListResult{Host: hostName, Rules: rules}, nil
}

func (daemon *Daemon) addCredential(
	ctx context.Context,
	request api.CredAddRequest,
) (api.CredAddResult, error) {
	if _, ok := daemon.host(request.Host); !ok {
		return api.CredAddResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	hostName, err := config.ParseHostName(request.Host)
	if err != nil {
		return api.CredAddResult{}, invalidParams(err)
	}

	credential, err := configCredentialRule(request.Rule)
	if err != nil {
		return api.CredAddResult{}, invalidParams(err)
	}

	if config.HasBracedSecret(credential.Template) {
		return api.CredAddResult{}, invalidParams(errors.New("credential template " + config.BracedSecretMessage))
	}

	repository := config.NewHosts(daemon.dirs.Config, daemon.dirs.State)

	document, err := repository.Load(ctx, hostName)
	if err != nil {
		return api.CredAddResult{}, fmt.Errorf("load host VM config %q: %w", request.Host, err)
	}

	credentials := slices.Clone(document.Value.Credentials)
	for _, current := range credentials {
		if current.Name == credential.Name {
			return api.CredAddResult{}, fmt.Errorf(
				"%w: credential %q already exists",
				errConflict,
				credential.Name,
			)
		}
	}

	credentials = append(credentials, credential)

	edited, err := config.EditHost(
		document,
		config.Edit{Path: "/credentials", Value: credentials, Delete: false},
	)
	if err != nil {
		return api.CredAddResult{}, invalidParams(err)
	}

	diff, err := repository.Write(ctx, hostName, edited, request.DryRun)
	if err != nil {
		return api.CredAddResult{}, fmt.Errorf("write host VM credentials: %w", err)
	}

	result := api.CredAddResult{
		Host:         request.Host,
		Rule:         apiCredentialRule(credential),
		Changed:      true,
		Diff:         diff,
		Verification: nil,
	}
	if request.DryRun {
		return result, nil
	}

	if credential.Source.Keychain != nil {
		result.Verification = keychainVerification()
	}

	if err := daemon.reloadAll(ctx); err != nil {
		if result.Verification != nil {
			if result.Verification.Reason == "" {
				result.Verification.Reason = credentialReasonUnavailable
				result.Verification.Message = "The selected keychain or credential source is unavailable."
			}

			return result, nil
		}

		return api.CredAddResult{}, fmt.Errorf("reload credentials: %w", err)
	}

	if result.Verification == nil {
		return result, nil
	}

	if _, err := daemon.testCredential(ctx, api.CredTestRequest{
		Host: request.Host,
		Name: request.Rule.Name,
	}); err != nil {
		reason, message := credentialFailure(err)
		result.Verification.Reason = reason
		result.Verification.Message = message

		return result, nil
	}

	result.Verification.Verified = true

	return result, nil
}

func (daemon *Daemon) removeCredential(
	ctx context.Context,
	request api.CredRemoveRequest,
) (api.CredRemoveResult, error) {
	if _, ok := daemon.host(request.Host); !ok {
		return api.CredRemoveResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	hostName, err := config.ParseHostName(request.Host)
	if err != nil {
		return api.CredRemoveResult{}, invalidParams(err)
	}

	name, err := config.ParseCredentialName(request.Name)
	if err != nil {
		return api.CredRemoveResult{}, invalidParams(err)
	}

	repository := config.NewHosts(daemon.dirs.Config, daemon.dirs.State)

	document, err := repository.Load(ctx, hostName)
	if err != nil {
		return api.CredRemoveResult{}, fmt.Errorf("load host VM config %q: %w", request.Host, err)
	}

	credentials := make([]config.Credential, 0, len(document.Value.Credentials))
	found := false

	for _, credential := range document.Value.Credentials {
		if credential.Name == name {
			found = true
			continue
		}

		credentials = append(credentials, credential)
	}

	result := api.CredRemoveResult{
		Host:    request.Host,
		Name:    request.Name,
		Changed: found,
		Diff:    "",
	}
	if !found {
		return result, nil
	}

	edited, err := config.EditHost(
		document,
		config.Edit{Path: "/credentials", Value: credentials, Delete: false},
	)
	if err != nil {
		return api.CredRemoveResult{}, invalidParams(err)
	}

	diff, err := repository.Write(ctx, hostName, edited, request.DryRun)
	if err != nil {
		return api.CredRemoveResult{}, fmt.Errorf("write host VM credentials: %w", err)
	}

	result.Diff = diff

	if !request.DryRun {
		if err := daemon.reloadAll(ctx); err != nil {
			return api.CredRemoveResult{}, fmt.Errorf("reload credentials: %w", err)
		}
	}

	return result, nil
}

func (daemon *Daemon) testCredential(
	ctx context.Context,
	request api.CredTestRequest,
) (api.CredTestResult, error) {
	actor, ok := daemon.host(request.Host)
	if !ok {
		return api.CredTestResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	actor.mu.Lock()
	manager := actor.credentialManager
	source := ""
	header := ""
	shape := ""

	if actor.effective != nil {
		for _, credential := range actor.effective.Credentials.Value {
			if string(credential.Name) == request.Name {
				source = credentialSourceKind(credential.Source)
				header = credential.Header
				shape = config.CredentialShape(credential.Template)

				break
			}
		}
	}
	actor.mu.Unlock()

	if manager == nil || source == "" {
		return api.CredTestResult{}, fmt.Errorf("%w: credential %q", errNotFound, request.Name)
	}

	if err := manager.Test(ctx, request.Name); err != nil {
		return api.CredTestResult{}, fmt.Errorf("test credential source: %w", err)
	}

	return api.CredTestResult{Success: true, Source: source, Header: header, Shape: shape}, nil
}

func configCredentialRule(rule api.CredentialRule) (config.Credential, error) {
	name, err := config.ParseCredentialName(rule.Name)
	if err != nil {
		return config.Credential{}, fmt.Errorf("parse credential name: %w", err)
	}

	var ttl *config.Duration

	if rule.TTL != nil {
		value := config.Duration(*rule.TTL)
		ttl = &value
	}

	source := config.CredentialSource{
		Keychain: nil,
		Command:  nil,
		File:     nil,
	}

	switch rule.Source.Kind {
	case "keychain":
		source.Keychain = &config.KeychainSource{
			Keychain: rule.Source.Keychain,
			Service:  rule.Source.Service,
			Account:  rule.Source.Account,
		}
	case "command":
		var timeout *config.Duration

		if rule.Source.Timeout != "" {
			value := config.Duration(rule.Source.Timeout)
			timeout = &value
		}

		source.Command = &config.CommandSource{
			Argv:    slices.Clone(rule.Source.Argv),
			Timeout: timeout,
		}
	case "file":
		source.File = &config.FileSource{Path: rule.Source.Path}
	default:
		return config.Credential{}, errors.New("credential source kind must be keychain, command, or file")
	}

	return config.Credential{
		Name:     name,
		Domain:   rule.Domain,
		Header:   rule.Header,
		Template: rule.Template,
		Source:   source,
		TTL:      ttl,
	}, nil
}

func apiCredentialRule(credential config.Credential) api.CredentialRule {
	var ttl *string

	if credential.TTL != nil {
		value := string(*credential.TTL)
		ttl = &value
	}

	source := api.CredentialRef{
		Kind:     credentialSourceKind(credential.Source),
		Keychain: "",
		Service:  "",
		Account:  "",
		Path:     "",
		Argv:     nil,
		Timeout:  "",
	}
	switch {
	case credential.Source.Keychain != nil:
		source.Keychain = credential.Source.Keychain.Keychain
		source.Service = credential.Source.Keychain.Service
		source.Account = credential.Source.Keychain.Account
	case credential.Source.Command != nil:
		source.Argv = slices.Clone(credential.Source.Command.Argv)
		if credential.Source.Command.Timeout != nil {
			source.Timeout = string(*credential.Source.Command.Timeout)
		}
	case credential.Source.File != nil:
		source.Path = credential.Source.File.Path
	}

	return api.CredentialRule{
		Name:     string(credential.Name),
		Domain:   credential.Domain,
		Header:   credential.Header,
		Template: credential.Template,
		Source:   source,
		TTL:      ttl,
	}
}

func credentialFailure(err error) (string, string) {
	if failure, ok := errors.AsType[*creds.Failure](err); ok {
		return failure.Code, failure.Error()
	}

	return credentialReasonUnavailable, "The selected keychain or credential source is unavailable."
}

func credentialSourceKind(source config.CredentialSource) string {
	switch {
	case source.Keychain != nil:
		return "keychain"
	case source.Command != nil:
		return "command"
	case source.File != nil:
		return "file"
	default:
		return ""
	}
}

func (daemon *Daemon) rotateCA(
	ctx context.Context,
	request api.CARotateRequest,
) (api.CARotateResult, error) {
	actor, ok := daemon.host(request.Host)
	if !ok {
		return api.CARotateResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	actor.mu.Lock()
	if actor.certificateAuthority == nil {
		actor.mu.Unlock()
		return api.CARotateResult{}, errors.New("host VM CA is unavailable")
	}

	if actor.lifecycle == api.HostStateRunning {
		release, err := actor.admitLiveRPCLocked(ctx)
		if err != nil {
			actor.mu.Unlock()
			return api.CARotateResult{}, err
		}
		defer release()
	}

	public, err := actor.certificateAuthority.Rotate(ctx)
	if err != nil {
		actor.mu.Unlock()

		return api.CARotateResult{}, fmt.Errorf("rotate host VM CA: %w", err)
	}

	actor.revokeInterceptionLocked()
	running := actor.lifecycle == api.HostStateRunning
	actor.mu.Unlock()

	containers := []string{}

	if running {
		client := guestclient.New(actor.agentSocket())

		containers, err = actor.publishTrust(ctx, client)
		if err != nil {
			actor.mu.Lock()
			vmGeneration := actor.vm.Generation
			actor.mu.Unlock()

			actor.logger.WarnContext(
				ctx,
				"CA rotation is pending guest trust publication",
				logging.Err(err),
			)
			go actor.captureGuestBootID(vmGeneration)

			return api.CARotateResult{
				Generation:        public.Generation,
				Fingerprint:       public.Fingerprint,
				RestartContainers: nil,
				Pending:           true,
			}, nil
		}
	}

	actor.mu.Lock()
	pending := actor.vm.CAPublishedGeneration != public.Generation
	actor.mu.Unlock()

	return api.CARotateResult{
		Generation:        public.Generation,
		Fingerprint:       public.Fingerprint,
		RestartContainers: containers,
		Pending:           pending,
	}, nil
}

func (daemon *Daemon) exportCA(request api.CAExportRequest) (api.CAExportResult, error) {
	actor, ok := daemon.host(request.Host)
	if !ok {
		return api.CAExportResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.certificateAuthority == nil {
		return api.CAExportResult{}, errors.New("host VM CA is unavailable")
	}

	public := actor.certificateAuthority.Status().Public
	if public.Generation == 0 || len(public.PEM) == 0 {
		return api.CAExportResult{}, errors.New("host VM public CA is unavailable")
	}

	bundle := roots.PEM()

	if len(bundle) != 0 && bundle[len(bundle)-1] != '\n' {
		bundle = append(bundle, '\n')
	}

	bundle = append(bundle, public.PEM...)

	return api.CAExportResult{
		Generation: public.Generation,
		BundlePEM:  bundle,
	}, nil
}

func (daemon *Daemon) doctorContainer(
	ctx context.Context,
	request api.DoctorContainerRequest,
) (api.DoctorContainerResult, error) {
	actor, ok := daemon.host(request.Host)
	if !ok {
		return api.DoctorContainerResult{}, fmt.Errorf("%w: host VM %q", errNotFound, request.Host)
	}

	actor.mu.Lock()

	running := actor.lifecycle == api.HostStateRunning
	if !running {
		actor.mu.Unlock()
		return api.DoctorContainerResult{}, errors.New("host VM is not running")
	}

	ctx, cancel := context.WithTimeout(ctx, liveRPCAdmissionTimeout)
	defer cancel()

	release, err := actor.admitLiveRPCLocked(ctx)
	actor.mu.Unlock()

	if err != nil {
		return api.DoctorContainerResult{}, err
	}

	defer release()

	report, err := guestclient.New(actor.agentSocket()).TrustReport(ctx, request.ContainerID)
	if err != nil {
		if remote, ok := errors.AsType[*guestclient.RemoteError](err); ok &&
			remote.Code == "not_found" {
			return api.DoctorContainerResult{}, fmt.Errorf(
				"%w: container %q trust report",
				errNotFound,
				request.ContainerID,
			)
		}

		return api.DoctorContainerResult{}, fmt.Errorf("read container trust report: %w", err)
	}

	return api.DoctorContainerResult{
		Generation: report.Generation,
		Injected:   slices.Clone(report.Injected),
		Skipped:    report.Skipped,
	}, nil
}

// The caller holds actor.mu and has selected the running VM, not an offline operation.
func (actor *host) admitLiveRPCLocked(ctx context.Context) (func(), error) {
	authority, generation := actor.adminEpoch.Load(), actor.vm.Generation

	release := actor.admission.acquireDemand("host_rpc")
	if release == nil {
		return nil, errors.New("host VM admission is closed")
	}

	if actor.ready.Load() && actor.readyForReleaseLocked(actor.readiness) {
		return release, nil
	}

	actor.mu.Unlock()

	waitCtx, cancel := context.WithTimeout(ctx, liveRPCAdmissionTimeout)
	defer cancel()

	err := actor.wake(waitCtx, audit.Demand, authority)

	actor.mu.Lock()
	if err != nil {
		release()
		return nil, err
	}

	if err := waitCtx.Err(); err != nil {
		release()
		return nil, fmt.Errorf("wait for live host VM admission: %w", err)
	}

	if actor.adminEpoch.Load() != authority || actor.vm.Generation != generation ||
		!actor.readyForReleaseLocked(actor.readiness) {
		release()
		return nil, errWakeFailed
	}

	return release, nil
}
