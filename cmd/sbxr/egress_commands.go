package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	localcli "github.com/albertsko/sbxr/internal/local/cli"
	"github.com/albertsko/sbxr/internal/local/config"
	"github.com/albertsko/sbxr/internal/proto/api"
)

const (
	egressListTableHeaders   = "HOST,GENERATION,VERDICT,RULE,SOURCE"
	egressDeniedTableHeaders = "ID,TIME,HOST,KIND,PROTO,DESTINATION,NAME,SOURCE,REASON,RULE,COUNT,GAP"
	egressActionAllow        = "allow"
	egressActionDeny         = "deny"
	egressActionRemove       = "remove"
)

type egressMutationOptions struct {
	host   string
	dryRun bool
	last   bool
}

type egressDeniedOptions struct {
	host   string
	kind   string
	proto  string
	reason string
	cursor uint64
	limit  uint32
	follow bool
}

func newEgressCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "egress",
		Short: "Inspect and change host VM egress policy",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			return command.Help()
		},
	}
	command.AddCommand(
		newEgressListCommand(deps, flags),
		newEgressMutationCommand(deps, flags, egressActionAllow),
		newEgressMutationCommand(deps, flags, egressActionDeny),
		newEgressMutationCommand(deps, flags, egressActionRemove),
		newEgressDeniedCommand(deps, flags),
	)

	return command
}

func newEgressListCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	var hostFlag string

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   listCommandUse,
		Short: "List effective egress rules and their sources",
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

			var result api.EgressListResult
			if err := client.Call(
				command.Context(),
				api.MethodEgressList,
				api.EgressListRequest{Host: string(host)},
				&result,
			); err != nil {
				return fmt.Errorf("list egress rules for host %s: %w", host, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(
					strings.Split(egressListTableHeaders, ","),
					egressRuleRows(result),
				)
			})
		},
	}
	addEgressHostFlag(command, &hostFlag)

	return command
}

func newEgressMutationCommand(
	deps *commandDeps,
	flags *globalFlags,
	action string,
) *cobra.Command {
	options := egressMutationOptions{}

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   action + " <rule>",
		Short: egressMutationDescription(action),
		Args: func(_ *cobra.Command, args []string) error {
			if action == egressActionAllow && options.last {
				if len(args) != 0 {
					return usageError("use either a rule argument or --last, not both")
				}

				return nil
			}

			if len(args) != 1 {
				return usageError(fmt.Sprintf(
					"sbxr egress %s accepts one rule argument",
					action,
				))
			}

			return nil
		},
		RunE: func(command *cobra.Command, args []string) error {
			host, err := resolveHostName(command.Context(), deps, options.host, nil)
			if err != nil {
				return err
			}

			if action == egressActionAllow && options.last {
				client, err := deps.daemonClient()
				if err != nil {
					return err
				}

				var result api.EgressAllowLastResult
				if err := client.Call(
					command.Context(),
					api.MethodEgressAllowLast,
					api.EgressAllowLastRequest{Host: string(host), DryRun: options.dryRun},
					&result,
				); err != nil {
					return fmt.Errorf("allow last denied destination for host %s: %w", host, err)
				}

				return renderEgressMutation(
					deps,
					flags,
					action,
					options.dryRun,
					result,
					result.Host,
					result.Rule,
					result.Changed,
					result.Diff,
				)
			}

			rule, err := parseEgressRuleArgument(args[0])
			if err != nil {
				return usageError(err.Error())
			}

			return callEgressMutation(
				command,
				deps,
				flags,
				action,
				string(host),
				string(rule),
				options.dryRun,
			)
		},
	}
	addEgressHostFlag(command, &options.host)
	command.Flags().BoolVar(&options.dryRun, "dry-run", false, "show the canonical config diff without writing")

	if action == egressActionAllow {
		command.Flags().BoolVar(&options.last, "last", false, "allow the last denied destination for this host")
	}

	return command
}

func callEgressMutation(
	command *cobra.Command,
	deps *commandDeps,
	flags *globalFlags,
	action, host, rule string,
	dryRun bool,
) error {
	client, err := deps.daemonClient()
	if err != nil {
		return err
	}

	switch action {
	case egressActionAllow:
		var result api.EgressAllowResult
		if err := client.Call(
			command.Context(),
			api.MethodEgressAllow,
			api.EgressAllowRequest{Host: host, Rule: rule, DryRun: dryRun},
			&result,
		); err != nil {
			return fmt.Errorf("allow egress rule %q for host %s: %w", rule, host, err)
		}

		return renderEgressMutation(
			deps,
			flags,
			action,
			dryRun,
			result,
			result.Host,
			result.Rule,
			result.Changed,
			result.Diff,
		)
	case egressActionDeny:
		var result api.EgressDenyResult
		if err := client.Call(
			command.Context(),
			api.MethodEgressDeny,
			api.EgressDenyRequest{Host: host, Rule: rule, DryRun: dryRun},
			&result,
		); err != nil {
			return fmt.Errorf("deny egress rule %q for host %s: %w", rule, host, err)
		}

		return renderEgressMutation(
			deps,
			flags,
			action,
			dryRun,
			result,
			result.Host,
			result.Rule,
			result.Changed,
			result.Diff,
		)
	case egressActionRemove:
		var result api.EgressRemoveResult
		if err := client.Call(
			command.Context(),
			api.MethodEgressRemove,
			api.EgressRemoveRequest{Host: host, Rule: rule, DryRun: dryRun},
			&result,
		); err != nil {
			return fmt.Errorf("remove egress rule %q for host %s: %w", rule, host, err)
		}

		return renderEgressMutation(
			deps,
			flags,
			action,
			dryRun,
			result,
			result.Host,
			result.Rule,
			result.Changed,
			result.Diff,
		)
	default:
		return fmt.Errorf("unsupported egress mutation %q", action)
	}
}

func renderEgressMutation(
	deps *commandDeps,
	flags *globalFlags,
	action string,
	dryRun bool,
	result any,
	host, rule string,
	changed bool,
	diff string,
) error {
	return renderData(deps, flags, result, func(display localcli.Renderer) error {
		status := action + " rule " + strconv.Quote(rule) + " for host " + host

		switch {
		case dryRun && changed:
			status = "Would " + status
		case !changed:
			status = "No change: " + status
		default:
			status = egressMutationPastTense(action) + " rule " + strconv.Quote(rule) + " for host " + host
		}

		if err := display.Line(status); err != nil {
			return fmt.Errorf("write egress mutation status: %w", err)
		}

		if diff == "" {
			return nil
		}

		if _, err := fmt.Fprint(deps.output, diff); err != nil {
			return fmt.Errorf("write egress config diff: %w", err)
		}

		if !strings.HasSuffix(diff, "\n") {
			if _, err := fmt.Fprintln(deps.output); err != nil {
				return fmt.Errorf("finish egress config diff: %w", err)
			}
		}

		return nil
	})
}

func newEgressDeniedCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	options := egressDeniedOptions{}

	command := &cobra.Command{ //nolint:exhaustruct_v5 // Cobra commands intentionally set only relevant fields.
		Use:   "denied",
		Short: "Show denied egress audit events",
		Args:  exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			host, err := resolveHostName(command.Context(), deps, options.host, nil)
			if err != nil {
				return err
			}

			request := api.EgressDeniedRequest{
				Filter: api.EgressDeniedFilter{
					Host:   string(host),
					Kind:   options.kind,
					Proto:  options.proto,
					Reason: options.reason,
				},
				Cursor: options.cursor,
				Limit:  options.limit,
				Follow: options.follow,
			}

			if options.follow {
				return followEgressDenied(command, deps, request)
			}

			client, err := deps.daemonClient()
			if err != nil {
				return err
			}

			var result api.EgressDeniedResult
			if err := client.Call(
				command.Context(),
				api.MethodEgressDenied,
				request,
				&result,
			); err != nil {
				return fmt.Errorf("query denied egress for host %s: %w", host, err)
			}

			return renderData(deps, flags, result, func(display localcli.Renderer) error {
				return display.Table(
					strings.Split(egressDeniedTableHeaders, ","),
					egressDeniedRows(result.Events),
				)
			})
		},
	}
	addEgressHostFlag(command, &options.host)
	command.Flags().StringVar(&options.kind, "kind", "", "filter by event kind")
	command.Flags().StringVar(&options.proto, "proto", "", "filter by protocol")
	command.Flags().StringVar(&options.reason, "reason", "", "filter by denial reason")
	command.Flags().Uint64Var(&options.cursor, "cursor", 0, "return events after this audit ID")
	command.Flags().Uint32Var(&options.limit, "limit", 100, "maximum historical events to return")
	command.Flags().BoolVar(&options.follow, "follow", false, "print historical and new events as NDJSON")

	return command
}

func followEgressDenied(
	command *cobra.Command,
	deps *commandDeps,
	request api.EgressDeniedRequest,
) error {
	client, err := deps.daemonClient()
	if err != nil {
		return err
	}

	var result api.EgressDeniedResult

	connection, buffered, err := client.Switch(
		command.Context(),
		api.MethodEgressDenied,
		request,
		&result,
	)
	if err != nil {
		return fmt.Errorf("follow denied egress for host %s: %w", request.Filter.Host, err)
	}

	display := localcli.NewRenderer(deps.output, true, deps.environ)
	for _, event := range result.Events {
		if err := display.Data(event); err != nil {
			_ = connection.Close()
			return fmt.Errorf("render historical denied egress event: %w", err)
		}
	}

	if err := localcli.RelayOutput(deps.output, connection, buffered); err != nil {
		return fmt.Errorf("follow denied egress for host %s: %w", request.Filter.Host, err)
	}

	return nil
}

func addEgressHostFlag(command *cobra.Command, value *string) {
	command.Flags().StringVar(value, "host", "", "host VM name (defaults to default_host)")
}

func egressMutationDescription(action string) string {
	switch action {
	case egressActionAllow:
		return "Add an allow rule to one host VM"
	case egressActionDeny:
		return "Add a deny rule to one host VM"
	case egressActionRemove:
		return "Remove a rule from one host VM"
	default:
		panic("unsupported egress mutation " + action)
	}
}

func egressMutationPastTense(action string) string {
	switch action {
	case egressActionAllow:
		return "Allowed"
	case egressActionDeny:
		return "Denied"
	case egressActionRemove:
		return "Removed"
	default:
		return action
	}
}

func parseEgressRuleArgument(value string) (config.EgressRule, error) {
	rule := config.EgressRule(value)
	preset := config.PresetConfig{
		Version: config.CurrentVersion,
		Egress: &config.EgressPolicy{
			Allow: []config.EgressRule{rule},
			Deny:  nil,
		},
	}

	if err := config.ValidatePreset(&preset); err != nil {
		return "", fmt.Errorf("invalid egress rule %q: %w", value, err)
	}

	return rule, nil
}

func egressRuleRows(result api.EgressListResult) [][]string {
	rows := make([][]string, 0, len(result.Rules))
	for _, rule := range result.Rules {
		rows = append(rows, []string{
			result.Host,
			strconv.FormatUint(result.Generation, 10),
			rule.Verdict,
			rule.Rule,
			formatEgressRuleSource(rule.Source),
		})
	}

	return rows
}

func formatEgressRuleSource(source api.EgressRuleSource) string {
	switch {
	case source.File != "" && source.Line > 0:
		return source.File + ":" + strconv.Itoa(source.Line)
	case source.File != "":
		return source.File
	case source.Preset != "":
		return source.Kind + ":" + source.Preset
	default:
		return source.Kind
	}
}

func egressDeniedRows(events []api.EgressAuditEvent) [][]string {
	rows := make([][]string, 0, len(events))
	for _, event := range events {
		rows = append(rows, []string{
			strconv.FormatUint(event.ID, 10),
			event.Time.Format(time.RFC3339Nano),
			event.Host,
			event.Kind,
			event.Proto,
			event.Dst,
			event.Name,
			event.NameSource,
			event.Reason,
			event.Rule,
			strconv.FormatUint(uint64(event.Count), 10),
			formatEgressGap(event),
		})
	}

	return rows
}

func formatEgressGap(event api.EgressAuditEvent) string {
	if !event.Gap {
		return ""
	}

	if event.Error == "" {
		return "yes"
	}

	return "yes: " + event.Error
}
