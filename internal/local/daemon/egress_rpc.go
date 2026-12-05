package daemon

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"

	"github.com/albertsko/sbxr/internal/host/audit"
	"github.com/albertsko/sbxr/internal/host/egress/policy"
	"github.com/albertsko/sbxr/internal/host/network/flows"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/local/jsonrpc"
	"github.com/albertsko/sbxr/internal/proto/api"
)

type egressMutation struct {
	host    string
	rule    string
	changed bool
	diff    string
}

func (daemon *Daemon) listEgress(hostName string) (api.EgressListResult, error) {
	actor, ok := daemon.host(hostName)
	if !ok {
		return api.EgressListResult{}, fmt.Errorf("%w: host VM %q", errNotFound, hostName)
	}

	actor.mu.Lock()
	defer actor.mu.Unlock()

	if actor.effective == nil {
		return api.EgressListResult{}, fmt.Errorf(
			"host VM %q has no valid effective config: %s",
			hostName,
			actor.configError,
		)
	}

	rules := make(
		[]api.EgressRule,
		0,
		len(actor.effective.Egress.Allow)+len(actor.effective.Egress.Deny),
	)
	for _, attributed := range actor.effective.Egress.Allow {
		rules = append(rules, apiEgressRule("allow", attributed))
	}

	for _, attributed := range actor.effective.Egress.Deny {
		rules = append(rules, apiEgressRule("deny", attributed))
	}

	return api.EgressListResult{
		Host:       hostName,
		Generation: actor.egressGen,
		Rules:      rules,
	}, nil
}

func apiEgressRule(
	verdict string,
	attributed config.Attributed[config.EgressRule],
) api.EgressRule {
	return api.EgressRule{
		Verdict: verdict,
		Rule:    string(attributed.Value),
		Source: api.EgressRuleSource{
			Kind:   string(attributed.Source.Kind),
			File:   attributed.Source.File,
			Line:   attributed.Source.Line,
			Preset: string(attributed.Source.Preset),
		},
	}
}

func (daemon *Daemon) allowEgress(
	ctx context.Context,
	request api.EgressAllowRequest,
) (api.EgressAllowResult, error) {
	result, err := daemon.mutateEgress(
		ctx,
		request.Host,
		request.Rule,
		"allow",
		request.DryRun,
	)
	if err != nil {
		return api.EgressAllowResult{}, err
	}

	return api.EgressAllowResult{
		Host:    result.host,
		Rule:    result.rule,
		Changed: result.changed,
		Diff:    result.diff,
	}, nil
}

func (daemon *Daemon) denyEgress(
	ctx context.Context,
	request api.EgressDenyRequest,
) (api.EgressDenyResult, error) {
	result, err := daemon.mutateEgress(
		ctx,
		request.Host,
		request.Rule,
		"deny",
		request.DryRun,
	)
	if err != nil {
		return api.EgressDenyResult{}, err
	}

	return api.EgressDenyResult{
		Host:    result.host,
		Rule:    result.rule,
		Changed: result.changed,
		Diff:    result.diff,
	}, nil
}

func (daemon *Daemon) removeEgress(
	ctx context.Context,
	request api.EgressRemoveRequest,
) (api.EgressRemoveResult, error) {
	result, err := daemon.mutateEgress(
		ctx,
		request.Host,
		request.Rule,
		"remove",
		request.DryRun,
	)
	if err != nil {
		return api.EgressRemoveResult{}, err
	}

	return api.EgressRemoveResult{
		Host:    result.host,
		Rule:    result.rule,
		Changed: result.changed,
		Diff:    result.diff,
	}, nil
}

func (daemon *Daemon) mutateEgress(
	ctx context.Context,
	hostName string,
	ruleText string,
	action string,
	dryRun bool,
) (egressMutation, error) {
	if _, ok := daemon.host(hostName); !ok {
		return egressMutation{}, fmt.Errorf("%w: host VM %q", errNotFound, hostName)
	}

	name, err := config.ParseHostName(hostName)
	if err != nil {
		return egressMutation{}, invalidParams(err)
	}

	rule, err := policy.ParseRule(ruleText)
	if err != nil {
		return egressMutation{}, invalidParams(fmt.Errorf("invalid egress rule %q: %w", ruleText, err))
	}

	canonical := rule.String()
	repository := config.NewHosts(daemon.dirs.Config, daemon.dirs.State)

	document, err := repository.Load(ctx, name)
	if err != nil {
		return egressMutation{}, fmt.Errorf("load host VM config %q: %w", hostName, err)
	}

	var allow, deny []config.EgressRule
	if document.Value.Egress != nil {
		allow = slices.Clone(document.Value.Egress.Allow)
		deny = slices.Clone(document.Value.Egress.Deny)
	}

	allowWithout, hadAllow := removeEgressRule(allow, canonical)
	denyWithout, hadDeny := removeEgressRule(deny, canonical)

	var changed bool

	switch action {
	case "allow":
		changed = !hadAllow || hadDeny
		if changed {
			allow = slices.Clone(allowWithout)
			allow = append(allow, config.EgressRule(canonical))
			deny = denyWithout
		}
	case "deny":
		changed = !hadDeny || hadAllow
		if changed {
			allow = allowWithout
			deny = slices.Clone(denyWithout)
			deny = append(deny, config.EgressRule(canonical))
		}
	case "remove":
		changed = hadAllow || hadDeny
		if changed {
			allow = allowWithout
			deny = denyWithout
		}
	default:
		return egressMutation{}, fmt.Errorf("unsupported egress mutation %q", action)
	}

	result := egressMutation{
		host:    hostName,
		rule:    canonical,
		changed: changed,
		diff:    "",
	}
	if !changed {
		return result, nil
	}

	edited, err := config.EditHost(
		document,
		config.Edit{Path: "/egress/allow", Value: allow, Delete: false},
		config.Edit{Path: "/egress/deny", Value: deny, Delete: false},
	)
	if err != nil {
		return egressMutation{}, fmt.Errorf("edit host VM egress policy: %w", err)
	}

	diff, err := repository.Write(ctx, name, edited, dryRun)
	if err != nil {
		return egressMutation{}, fmt.Errorf("write host VM egress policy: %w", err)
	}

	result.diff = diff

	if !dryRun {
		if err := daemon.reloadAll(ctx); err != nil {
			return egressMutation{}, fmt.Errorf("reload egress policy: %w", err)
		}
	}

	return result, nil
}

func removeEgressRule(
	rules []config.EgressRule,
	canonical string,
) ([]config.EgressRule, bool) {
	result := make([]config.EgressRule, 0, len(rules))
	found := false

	for _, candidate := range rules {
		parsed, err := policy.ParseRule(string(candidate))
		if err == nil && parsed.String() == canonical {
			found = true

			continue
		}

		result = append(result, candidate)
	}

	return result, found
}

func (daemon *Daemon) deniedEgress(
	ctx context.Context,
	request api.EgressDeniedRequest,
) (api.EgressDeniedResult, error) {
	filter := auditFilter(request.Filter)

	events, cursor, err := daemon.audit.Query(
		ctx,
		filter,
		request.Cursor,
		int(request.Limit),
	)
	if err != nil {
		return api.EgressDeniedResult{}, fmt.Errorf("query denied egress audit events: %w", err)
	}

	return api.EgressDeniedResult{
		Events: mapAuditEvents(events),
		Cursor: cursor,
	}, nil
}

func auditFilter(filter api.EgressDeniedFilter) audit.Filter {
	return audit.Filter{
		Host:    filter.Host,
		Kind:    filter.Kind,
		Proto:   filter.Proto,
		Verdict: policy.VerdictDeny.String(),
		Reason:  filter.Reason,
	}
}

func mapAuditEvents(events []audit.Event) []api.EgressAuditEvent {
	result := make([]api.EgressAuditEvent, 0, len(events))
	for _, event := range events {
		result = append(result, mapAuditEvent(event))
	}

	return result
}

func mapAuditEvent(event audit.Event) api.EgressAuditEvent {
	nameSource := event.NameSource
	if nameSource == "" {
		nameSource = auditNameSourceNone
	}

	return api.EgressAuditEvent{
		ID:         event.ID,
		Time:       event.Time,
		Host:       event.Host,
		Kind:       event.Kind,
		Proto:      event.Proto,
		Dst:        event.Dst,
		Name:       event.Name,
		NameSource: nameSource,
		Verdict:    event.Verdict,
		Reason:     event.Reason,
		Rule:       event.Rule,
		Generation: event.Generation,
		Count:      event.Count,
		Gap:        event.Gap,
		Error:      event.Error,
	}
}

func (daemon *Daemon) allowLastEgress(
	ctx context.Context,
	request api.EgressAllowLastRequest,
) (api.EgressAllowLastResult, error) {
	event, found, err := daemon.lastDenied(request.Host)
	if err != nil {
		return api.EgressAllowLastResult{}, err
	}

	if !found {
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: host VM %q has no denied destination to allow",
			errNotFound,
			request.Host,
		)
	}

	if event.Kind == auditKindCredential {
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: the last denial is a credential safety failure; "+
				"fix the credential or request instead of adding an egress rule",
			errPolicyDeny,
		)
	}

	switch event.Reason {
	case policy.ReasonFixedDeny.String():
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: the last denied flow is a fixed deny and cannot be allowed",
			errPolicyDeny,
		)
	case policy.ReasonConfigClosed.String():
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: the last denied flow used a closed config; fix the host VM config first",
			errPolicyDeny,
		)
	case policy.ReasonUnclassified.String():
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: the last denied flow is unclassified and has no verified name; add an exact IP rule explicitly",
			errPolicyDeny,
		)
	case flows.ReasonCredentialHTTPS,
		flows.ReasonCredentialECH,
		flows.ReasonCredentialUnbound,
		flows.ReasonCredentialTLS:
		return api.EgressAllowLastResult{}, fmt.Errorf(
			"%w: the last denial is a credential safety failure; "+
				"fix the credential or request instead of adding an egress rule",
			errPolicyDeny,
		)
	}

	rule, err := narrowestAuditRule(event)
	if err != nil {
		return api.EgressAllowLastResult{}, fmt.Errorf("%w: %w", errPolicyDeny, err)
	}

	mutation, err := daemon.mutateEgress(
		ctx,
		request.Host,
		rule,
		"allow",
		request.DryRun,
	)
	if err != nil {
		return api.EgressAllowLastResult{}, err
	}

	return api.EgressAllowLastResult{
		Host:    mutation.host,
		Rule:    mutation.rule,
		Changed: mutation.changed,
		Diff:    mutation.diff,
	}, nil
}

func (daemon *Daemon) lastDenied(hostName string) (audit.Event, bool, error) {
	if _, ok := daemon.host(hostName); !ok {
		return audit.Event{}, false, fmt.Errorf("%w: host VM %q", errNotFound, hostName)
	}

	event, found := daemon.audit.LastDenied(hostName)

	return event, found, nil
}

func narrowestAuditRule(event audit.Event) (string, error) {
	if auditEventHasVerifiedName(event) {
		rule, err := policy.ParseRule(event.Name)
		if err != nil {
			return "", fmt.Errorf("the last denied flow has an invalid verified name: %w", err)
		}

		return rule.String(), nil
	}

	destination, err := netip.ParseAddrPort(event.Dst)
	if err != nil {
		return "", fmt.Errorf("the last denied flow has no usable destination: %w", err)
	}

	return destination.Addr().Unmap().String(), nil
}

func auditEventHasVerifiedName(event audit.Event) bool {
	if event.Name == "" ||
		event.NameSource == "" ||
		event.NameSource == auditNameSourceNone {
		return false
	}

	switch event.Reason {
	case policy.ReasonDefaultDeny.String():
		return event.Kind == auditKindDNS || event.Kind == auditKindFlow
	case policy.ReasonDenyRule.String():
		if event.Rule == "" {
			return false
		}

		if _, err := netip.ParseAddr(event.Rule); err == nil {
			return false
		}

		if _, err := netip.ParsePrefix(event.Rule); err == nil {
			return false
		}

		return true
	default:
		return false
	}
}

func (daemon *Daemon) serveDeniedEgressFollow(
	ctx context.Context,
	conn *net.UnixConn,
	writer *jsonrpc.Writer,
	request jsonrpc.Request,
	params api.EgressDeniedRequest,
) error {
	result, err := daemon.deniedEgress(ctx, params)
	if err != nil {
		return writeDeniedEgressError(writer, request.ID, err)
	}

	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	events, err := daemon.audit.Follow(
		followCtx,
		auditFilter(params.Filter),
		result.Cursor,
	)
	if err != nil {
		return writeDeniedEgressError(writer, request.ID, err)
	}

	if err := writer.WriteResult(request.ID, result); err != nil {
		return fmt.Errorf("write Egress.Denied follow response: %w", err)
	}

	go func() {
		_, _ = io.Copy(io.Discard, conn)

		cancel()
	}()

	for event := range events {
		payload, err := json.Marshal(mapAuditEvent(event))
		if err != nil {
			return fmt.Errorf("encode followed egress audit event: %w", err)
		}

		if err := writeRawLine(conn, payload); err != nil {
			return fmt.Errorf("write followed egress audit event: %w", err)
		}
	}

	return nil
}

func writeDeniedEgressError(
	writer *jsonrpc.Writer,
	id jsonrpc.ID,
	err error,
) error {
	if writeErr := writer.WriteError(id, rpcError(err)); writeErr != nil {
		return fmt.Errorf("write Egress.Denied error response: %w", writeErr)
	}

	return nil
}

func writeRawLine(writer io.Writer, payload []byte) error {
	payload = append(payload, '\n')

	for len(payload) != 0 {
		written, err := writer.Write(payload)
		if err != nil {
			return fmt.Errorf("write NDJSON bytes: %w", err)
		}

		if written <= 0 || written > len(payload) {
			return io.ErrShortWrite
		}

		payload = payload[written:]
	}

	return nil
}
