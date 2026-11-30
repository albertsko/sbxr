package policy

//go:generate go tool enumer -type=Verdict,Reason,Proto -linecomment -json -output=enums_enumer.go

// Verdict is an egress policy result.
type Verdict uint8

const (
	VerdictAllow Verdict = iota // allow
	VerdictDeny                 // deny
)

// Reason explains an egress policy result.
type Reason uint8

const (
	ReasonFixedDeny         Reason = iota // fixed_deny
	ReasonDenyRule                        // deny_rule
	ReasonAllowRule                       // allow_rule
	ReasonDefaultDeny                     // default_deny
	ReasonUnclassified                    // unclassified
	ReasonUDPDomainOnly                   // udp_domain_only
	ReasonConfigClosed                    // config_closed
	ReasonCredentialHTTPS                 // credential_https_required
	ReasonCredentialECH                   // credential_ech
	ReasonCredentialUnbound               // credential_unbound
	ReasonCredentialTLS                   // credential_tls_required
)

// Proto is an IP transport protocol.
type Proto uint8

const (
	ProtoTCP Proto = iota // tcp
	ProtoUDP              // udp
)
