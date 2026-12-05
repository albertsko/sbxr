package api

// CredentialRef is a nonsecret reference to one credential source.
type CredentialRef struct {
	Kind     string   `json:"kind"`
	Keychain string   `json:"keychain,omitempty"`
	Service  string   `json:"service,omitempty"`
	Account  string   `json:"account,omitempty"`
	Path     string   `json:"path,omitempty"`
	Argv     []string `json:"argv,omitzero"`
	Timeout  string   `json:"timeout,omitempty"`
}

// CredentialRule is one nonsecret credential rule.
type CredentialRule struct {
	Name     string        `json:"name"`
	Domain   string        `json:"domain"`
	Header   string        `json:"header"`
	Template string        `json:"template"`
	Source   CredentialRef `json:"source"`
	TTL      *string       `json:"ttl,omitempty"`
}

// CredAddRequest adds one credential rule to a host VM config.
type CredAddRequest struct {
	Host   string         `json:"host"`
	Rule   CredentialRule `json:"rule"`
	DryRun bool           `json:"dry_run"`
}

// CredAddResult reports a credential config edit.
type CredAddResult struct {
	Host         string                  `json:"host"`
	Rule         CredentialRule          `json:"rule"`
	Changed      bool                    `json:"changed"`
	Diff         string                  `json:"diff"`
	Verification *CredentialVerification `json:"verification,omitempty"`
}

// CredentialVerification reports a saved keychain reference's uncached verification.
type CredentialVerification struct {
	Verified bool            `json:"verified"`
	Reason   string          `json:"reason,omitempty"`
	Message  string          `json:"message,omitempty"`
	Notice   string          `json:"notice,omitempty"`
	Helper   *KeychainHelper `json:"helper,omitempty"`
}

// KeychainHelper identifies the public pinned macOS helper artifact.
type KeychainHelper struct {
	Path     string `json:"path"`
	Version  string `json:"version"`
	Digest   string `json:"digest"`
	Protocol int    `json:"protocol"`
}

// CredRemoveRequest removes one credential rule from a host VM config.
type CredRemoveRequest struct {
	Host   string `json:"host"`
	Name   string `json:"name"`
	DryRun bool   `json:"dry_run"`
}

// CredRemoveResult reports a credential config edit.
type CredRemoveResult struct {
	Host    string `json:"host"`
	Name    string `json:"name"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

// CredListRequest requests nonsecret credential metadata.
type CredListRequest struct {
	Host string `json:"host"`
}

// CredListResult contains nonsecret credential metadata.
type CredListResult struct {
	Host  string           `json:"host"`
	Rules []CredentialRule `json:"rules"`
}

// CredTestRequest requests one uncached credential resolution.
type CredTestRequest struct {
	Host string `json:"host"`
	Name string `json:"name"`
}

// CredTestResult reports only success and source kind.
type CredTestResult struct {
	Success bool   `json:"success"`
	Source  string `json:"source"`
	Header  string `json:"header"` // Header is the injected request header name.
	Shape   string `json:"shape"`  // Shape is the rendered header value with the secret replaced by <secret>.
}

// CARotateRequest rotates one host VM CA.
type CARotateRequest struct {
	Host string `json:"host"`
}

// CARotateResult reports the staged or published CA generation.
type CARotateResult struct {
	Generation        uint64   `json:"generation"`
	Fingerprint       string   `json:"fingerprint"`
	RestartContainers []string `json:"restart_containers,omitzero"`
	Pending           bool     `json:"pending"`
}

// CAExportRequest requests one host VM's public build bundle.
type CAExportRequest struct {
	Host string `json:"host"`
}

// CAExportResult contains public trust only.
type CAExportResult struct {
	Generation uint64 `json:"generation"`
	BundlePEM  []byte `json:"bundle_pem"`
}

// DoctorContainerRequest requests public trust metadata for one container.
type DoctorContainerRequest struct {
	Host        string `json:"host"`
	ContainerID string `json:"container_id"`
}

// DoctorContainerResult reports injected and preserved trust variables.
type DoctorContainerResult struct {
	Generation uint64            `json:"generation"`
	Injected   []string          `json:"injected"`
	Skipped    map[string]string `json:"skipped"`
}
