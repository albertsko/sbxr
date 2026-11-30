package api

import "time"

// EgressListRequest requests effective egress rules for one host VM.
type EgressListRequest struct {
	Host string `json:"host"`
}

// EgressListResult contains effective egress rules and their sources.
type EgressListResult struct {
	Host       string       `json:"host"`
	Generation uint64       `json:"generation"`
	Rules      []EgressRule `json:"rules"`
}

// EgressRule is one source-attributed effective egress rule.
type EgressRule struct {
	Verdict string           `json:"verdict"`
	Rule    string           `json:"rule"`
	Source  EgressRuleSource `json:"source"`
}

// EgressRuleSource identifies where an effective egress rule came from.
type EgressRuleSource struct {
	Kind   string `json:"kind"`
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitzero"`
	Preset string `json:"preset,omitempty"`
}

// EgressAllowRequest requests an allow rule in one host VM file.
type EgressAllowRequest struct {
	Host   string `json:"host"`
	Rule   string `json:"rule"`
	DryRun bool   `json:"dry_run"`
}

// EgressAllowResult contains the canonical config diff for an allow rule.
type EgressAllowResult struct {
	Host    string `json:"host"`
	Rule    string `json:"rule"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

// EgressDenyRequest requests a deny rule in one host VM file.
type EgressDenyRequest struct {
	Host   string `json:"host"`
	Rule   string `json:"rule"`
	DryRun bool   `json:"dry_run"`
}

// EgressDenyResult contains the canonical config diff for a deny rule.
type EgressDenyResult struct {
	Host    string `json:"host"`
	Rule    string `json:"rule"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

// EgressRemoveRequest requests removal of a rule from one host VM file.
type EgressRemoveRequest struct {
	Host   string `json:"host"`
	Rule   string `json:"rule"`
	DryRun bool   `json:"dry_run"`
}

// EgressRemoveResult contains the canonical config diff for a removed rule.
type EgressRemoveResult struct {
	Host    string `json:"host"`
	Rule    string `json:"rule"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

// EgressDeniedRequest requests denied audit events after Cursor.
//
// When Follow is true, a successful response switches the connection to an
// NDJSON stream of EgressAuditEvent values.
type EgressDeniedRequest struct {
	Filter EgressDeniedFilter `json:"filter"`
	Cursor uint64             `json:"cursor,omitzero"`
	Limit  uint32             `json:"limit,omitzero"`
	Follow bool               `json:"follow,omitzero"`
}

// EgressDeniedFilter selects denied audit events. Empty fields match all values.
type EgressDeniedFilter struct {
	Host   string `json:"host,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Proto  string `json:"proto,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// EgressDeniedResult contains denied events and the next cursor.
type EgressDeniedResult struct {
	Events []EgressAuditEvent `json:"events"`
	Cursor uint64             `json:"cursor"`
}

// EgressAuditEvent is the secret-free wire representation of an audit event.
//
// This type deliberately has no fields for headers, URLs, request lines,
// bodies, or secret values.
type EgressAuditEvent struct {
	ID         uint64    `json:"id"`
	Time       time.Time `json:"time"`
	Host       string    `json:"host,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	Proto      string    `json:"proto,omitempty"`
	Dst        string    `json:"dst,omitempty"`
	Name       string    `json:"name,omitempty"`
	NameSource string    `json:"name_source,omitempty"`
	Verdict    string    `json:"verdict,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Rule       string    `json:"rule,omitempty"`
	Generation uint64    `json:"generation,omitzero"`
	Count      uint32    `json:"count"`
	Gap        bool      `json:"gap,omitzero"`
	Error      string    `json:"error,omitempty"`
}

// EgressAllowLastRequest requests the narrowest rule for the last denial.
type EgressAllowLastRequest struct {
	Host   string `json:"host"`
	DryRun bool   `json:"dry_run"`
}

// EgressAllowLastResult contains the proposed rule and canonical config diff.
type EgressAllowLastResult struct {
	Host    string `json:"host"`
	Rule    string `json:"rule"`
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}
