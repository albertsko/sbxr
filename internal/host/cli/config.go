package cli

import (
	"fmt"
	"net/url"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"

	"github.com/albertsko/sbxr/internal/host/config"
	"github.com/albertsko/sbxr/internal/host/runtime"
)

func newConfig() *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Use = "config [NAME]"
	cmd.Short = "Show applied settings or edit a stopped VM"
	cmd.Example = "  sbxr config --cpu 4 --mem 4G\n  sbxr config dev --docker=false\n  sbxr config --apply"
	cmd.Args = cobra.MaximumNArgs(1)
	flags := cmd.Flags()
	jsonOutput := flags.Bool("json", false, "Print JSON")
	apply := flags.Bool("apply", false, "Apply pending YAML edits")
	cpu := flags.Int("cpu", 0, "Number of CPUs")
	mem := flags.String("mem", "", "Memory size in M, G, MiB or GiB")
	autostart := flags.Bool("autostart", false, "Start at login (use =false to disable)")
	dns := flags.String("dns", "", "Resolver: auto, host, cloudflare or quad9")
	egress := flags.String("egress", "", "Outbound policy: hostnames, allowlist, all or none")
	docker := flags.Bool("docker", false, "Enable the Docker relay (use =false to disable)")
	private := flags.StringArray("private-domain", nil, "Replace private DNS suffixes (repeatable)")
	allowed := flags.StringArray("allow-domain", nil, "Replace allowed hosts (repeatable)")
	ports := flags.StringArrayP("publish", "p", nil, "Replace published ports: [address:]host-port:guest-port[/tcp|udp] (repeatable)")
	flags.Bool("clear-private-domains", false, "Remove all private DNS suffixes")
	flags.Bool("clear-allowed-domains", false, "Remove all allowed hosts")
	flags.Bool("clear-ports", false, "Remove all published ports")
	cmd.MarkFlagsMutuallyExclusive("private-domain", "clear-private-domains")
	cmd.MarkFlagsMutuallyExclusive("allow-domain", "clear-allowed-domains")
	cmd.MarkFlagsMutuallyExclusive("publish", "clear-ports")

	updates := map[string]func(*config.Settings){
		"cpu":                   func(s *config.Settings) { s.CPU = *cpu },
		"mem":                   func(s *config.Settings) { s.Mem = *mem },
		"autostart":             func(s *config.Settings) { s.Autostart = *autostart },
		"dns":                   func(s *config.Settings) { s.DNS = *dns },
		"egress":                func(s *config.Settings) { s.Egress = *egress },
		"docker":                func(s *config.Settings) { s.Docker = *docker },
		"private-domain":        func(s *config.Settings) { s.PrivateDomains = *private },
		"allow-domain":          func(s *config.Settings) { s.AllowedDomains = *allowed },
		"publish":               func(s *config.Settings) { s.Publish = *ports },
		"clear-private-domains": func(s *config.Settings) { s.PrivateDomains = []string{} },
		"clear-allowed-domains": func(s *config.Settings) { s.AllowedDomains = []string{} },
		"clear-ports":           func(s *config.Settings) { s.Publish = []string{} },
	}
	for key := range updates {
		cmd.MarkFlagsMutuallyExclusive("apply", key)
	}

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		store, name, err := selected(args)
		if err != nil {
			return err
		}

		var edits []func(*config.Settings)

		for key, update := range updates {
			if flags.Changed(key) {
				edits = append(edits, update)
			}
		}

		if *apply {
			if err := store.Apply(name); err != nil {
				return fmt.Errorf("apply settings: %w", err)
			}
		}

		if len(edits) > 0 {
			if err := store.Edit(name, edits...); err != nil {
				return fmt.Errorf("save settings: %w", err)
			}
		}

		return showConfig(cmd, store, name, *jsonOutput)
	}

	return cmd
}

type applied struct {
	config.Settings
	Pending    bool    `json:"pending"`
	DockerHost *string `json:"docker_host"`
}

func showConfig(cmd *cobra.Command, store config.Store, name string, jsonOutput bool) error {
	_, settings, err := store.Load(name)
	if err != nil {
		return fmt.Errorf("read settings: %w", err)
	}

	pending, err := store.Pending(name)
	if err != nil {
		return fmt.Errorf("check pending edits: %w", err)
	}

	if jsonOutput {
		result := applied{Settings: settings, Pending: pending, DockerHost: nil}
		if settings.Docker {
			var endpoint url.URL

			endpoint.Scheme = "unix"
			endpoint.Path = runtime.DockerPath(store.State, name)
			result.DockerHost = new(endpoint.String())
		}

		return writeJSON(cmd, result)
	}

	if pending {
		cmd.PrintErrf("Pending edits in %s. Run 'sbxr config %s --apply' to apply them.\n", store.Path(name), name)
	}

	data, err := yaml.Dump(settings, yaml.WithIndent(2))
	if err != nil {
		return fmt.Errorf("format settings: %w", err)
	}

	return writeText(cmd, string(data))
}
