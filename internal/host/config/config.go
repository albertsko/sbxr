// Package config stores installed VM metadata, desired and applied settings.
package config

const (
	DefaultDisk  = "64GiB"
	DefaultImage = "ghcr.io/albertsko/sbxr-docker:latest"
)

type Store struct {
	Config, State, Cache string
	loginPath            string
}

type Metadata struct {
	Name       string   `json:"name"`
	Source     string   `json:"source"`
	Digest     string   `json:"digest"`
	Arch       string   `json:"arch"`
	Disk       string   `json:"disk"`
	Entrypoint []string `json:"entrypoint"`
	Cmd        []string `json:"cmd"`
	Env        []string `json:"env"`
	User       string   `json:"user"`
	WorkingDir string   `json:"working_dir"`
	StopSignal string   `json:"stop_signal"`
}

type Settings struct {
	Version        int          `yaml:"version" json:"version"`
	CPU            int          `yaml:"cpu" json:"cpu"`
	Mem            string       `yaml:"mem" json:"mem"`
	Autostart      bool         `yaml:"autostart" json:"autostart"`
	DNS            string       `yaml:"dns" json:"dns"`
	Egress         string       `yaml:"egress" json:"egress"`
	PrivateDomains []string     `yaml:"private_domains" json:"private_domains"`
	AllowedDomains []string     `yaml:"allowed_domains" json:"allowed_domains"`
	Publish        []string     `yaml:"publish" json:"publish"`
	Docker         bool         `yaml:"docker" json:"docker"`
	Credentials    []Credential `yaml:"credentials" json:"credentials"`
}

type Credential struct {
	Host     string   `yaml:"host" json:"host"`
	Env      string   `yaml:"env,omitempty" json:"env,omitempty"`
	Command  []string `yaml:"command,omitempty" json:"command,omitempty"`
	Header   string   `yaml:"header,omitempty" json:"header,omitempty"`
	Template string   `yaml:"template,omitempty" json:"template,omitempty"`
}

func Defaults(explicitSource bool) Settings {
	return Settings{
		Version:        1,
		CPU:            2,
		Mem:            "2GiB",
		Autostart:      false,
		DNS:            "auto",
		Egress:         "hostnames",
		Docker:         !explicitSource,
		PrivateDomains: []string{},
		AllowedDomains: []string{},
		Publish:        []string{},
		Credentials:    []Credential{},
	}
}
