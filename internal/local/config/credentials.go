package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/textproto"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	credentialSecretMarker  = "{secret}"
	maxCredentialValueBytes = 16 << 10
	maxCommandTimeout       = 30 * time.Second
)

var forbiddenCredentialHeaders = map[string]struct{}{
	"connection":          {},
	"content-length":      {},
	"host":                {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"proxy-connection":    {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
}

func validateCredentials(credentials []Credential) error {
	var errs []error

	names := make(map[CredentialName]struct{}, len(credentials))
	pairs := make(map[string]struct{}, len(credentials))

	for index, credential := range credentials {
		label := fmt.Sprintf("credential rule %d", index+1)

		name, nameErr := ParseCredentialName(string(credential.Name))
		if nameErr != nil {
			errs = append(errs, fmt.Errorf("%s has an invalid name", label))
		} else if _, duplicate := names[name]; duplicate {
			errs = append(errs, fmt.Errorf("%s duplicates another name", label))
		} else {
			names[name] = struct{}{}
		}

		domain, domainErr := canonicalCredentialDomain(credential.Domain)
		if domainErr != nil {
			errs = append(errs, fmt.Errorf("%s has an invalid domain", label))
		}

		header, headerErr := canonicalCredentialHeader(credential.Header)
		if headerErr != nil {
			errs = append(errs, fmt.Errorf("%s has an invalid or reserved header", label))
		}

		if domainErr == nil && headerErr == nil {
			pair := domain + "\x00" + strings.ToLower(header)
			if _, duplicate := pairs[pair]; duplicate {
				errs = append(errs, fmt.Errorf("%s duplicates another domain and header pair", label))
			} else {
				pairs[pair] = struct{}{}
			}
		}

		if err := validateCredentialTemplate(credential.Template); err != nil {
			errs = append(errs, fmt.Errorf("%s has an invalid template", label))
		}

		if credential.TTL != nil {
			ttl, err := time.ParseDuration(string(*credential.TTL))
			if err != nil || ttl < 0 {
				errs = append(errs, fmt.Errorf("%s TTL must be a non-negative duration", label))
			}
		}

		errs = append(errs, validateCredentialSource(label, &credential.Source))
	}

	return errors.Join(errs...)
}

func validateCredentialSource(label string, source *CredentialSource) error {
	count := 0
	if source.Keychain != nil {
		count++
	}

	if source.Command != nil {
		count++
	}

	if source.File != nil {
		count++
	}

	if count != 1 {
		return fmt.Errorf("%s must configure exactly one credential source", label)
	}

	switch {
	case source.Keychain != nil:
		if source.Keychain.Service == "" ||
			source.Keychain.Account == "" ||
			strings.IndexByte(source.Keychain.Service, 0) >= 0 ||
			strings.IndexByte(source.Keychain.Account, 0) >= 0 {
			return fmt.Errorf("%s keychain service and account are invalid", label)
		}

		if source.Keychain.Keychain != "" &&
			(!filepath.IsAbs(source.Keychain.Keychain) ||
				strings.IndexByte(source.Keychain.Keychain, 0) >= 0) {
			return fmt.Errorf("%s keychain path must be absolute", label)
		}
	case source.Command != nil:
		if len(source.Command.Argv) == 0 ||
			source.Command.Argv[0] == "" ||
			!filepath.IsAbs(source.Command.Argv[0]) {
			return fmt.Errorf("%s command executable must be an absolute physical-host path", label)
		}

		for _, argument := range source.Command.Argv {
			if strings.IndexByte(argument, 0) >= 0 {
				return fmt.Errorf("%s command arguments must not contain NUL", label)
			}
		}

		if source.Command.Timeout != nil {
			timeout, err := time.ParseDuration(string(*source.Command.Timeout))
			if err != nil || timeout <= 0 || timeout > maxCommandTimeout {
				return fmt.Errorf("%s command timeout must be positive and at most 30s", label)
			}
		}
	case source.File != nil:
		if source.File.Path == "" ||
			!filepath.IsAbs(source.File.Path) ||
			strings.IndexByte(source.File.Path, 0) >= 0 {
			return fmt.Errorf("%s file path must be absolute", label)
		}
	}

	return nil
}

func canonicalCredentialDomain(value string) (string, error) {
	if value == "" || !isASCIIString(value) {
		return "", errors.New("domain must be a nonempty ASCII DNS name")
	}

	if strings.ContainsAny(value, "*:/?#[]@") {
		return "", errors.New("domain must not contain wildcard, port, or URL syntax")
	}

	value = strings.TrimSuffix(value, ".")
	if value == "" || strings.HasSuffix(value, ".") {
		return "", errors.New("domain has an empty label")
	}

	if _, err := netip.ParseAddr(value); err == nil {
		return "", errors.New("domain must not be an IP address")
	}

	canonical := strings.ToLower(value)
	if len(canonical) > 253 {
		return "", errors.New("domain exceeds the DNS length limit")
	}

	for label := range strings.SplitSeq(canonical, ".") {
		if err := validateCredentialDNSLabel(label); err != nil {
			return "", err
		}
	}

	ascii, err := idna.Lookup.ToASCII(canonical)
	if err != nil || ascii != canonical {
		return "", errors.New("domain contains an invalid IDNA A-label")
	}

	return canonical, nil
}

func validateCredentialDNSLabel(label string) error {
	if label == "" {
		return errors.New("domain has an empty label")
	}

	if len(label) > 63 {
		return errors.New("domain label exceeds the DNS length limit")
	}

	for index := range len(label) {
		character := label[index]
		if isASCIIConfigLetter(character) || character >= '0' && character <= '9' {
			continue
		}

		if character != '-' || index == 0 || index == len(label)-1 {
			return errors.New("domain label is invalid")
		}
	}

	return nil
}

func canonicalCredentialHeader(value string) (string, error) {
	if value == "" || !isASCIIString(value) {
		return "", errors.New("header must be a nonempty ASCII field name")
	}

	for index := range len(value) {
		if !isCredentialHeaderByte(value[index]) {
			return "", errors.New("header field name is invalid")
		}
	}

	lower := strings.ToLower(value)
	if _, forbidden := forbiddenCredentialHeaders[lower]; forbidden {
		return "", errors.New("header field is reserved")
	}

	return textproto.CanonicalMIMEHeaderKey(value), nil
}

func validateCredentialTemplate(value string) error {
	if strings.Count(value, credentialSecretMarker) != 1 {
		return errors.New("template must contain {secret} exactly once")
	}

	if len(value)-len(credentialSecretMarker)+1 > maxCredentialValueBytes {
		return errors.New("template cannot produce a value within the size limit")
	}

	prefix, suffix, _ := strings.Cut(value, credentialSecretMarker)
	if !validCredentialFieldValue(prefix) || !validCredentialFieldValue(suffix) {
		return errors.New("template contains an invalid header field value")
	}

	return nil
}

// BracedSecretMessage explains how to fix a template that wraps the secret marker in extra braces.
//
// The message names the template marker and contains no credential.
// #nosec G101
const BracedSecretMessage = "uses {{secret}}; write {secret} instead, " +
	"because sbxr sends the extra braces around the secret"

// HasBracedSecret reports whether template wraps the {secret} marker in extra braces, as in {{secret}}.
func HasBracedSecret(template string) bool {
	prefix, suffix, found := strings.Cut(template, credentialSecretMarker)

	return found && (strings.HasSuffix(prefix, "{") || strings.HasPrefix(suffix, "}"))
}

// CredentialShape returns template with the secret marker replaced by a placeholder.
func CredentialShape(template string) string {
	return strings.Replace(template, credentialSecretMarker, "<secret>", 1)
}

func validCredentialFieldValue(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}

	for index := range len(value) {
		character := value[index]
		if character < 0x20 || character == 0x7f {
			return false
		}
	}

	return true
}

func isASCIIString(value string) bool {
	return utf8.ValidString(value) && len(value) == utf8.RuneCountInString(value)
}

func isASCIIConfigLetter(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

func isCredentialHeaderByte(value byte) bool {
	if isASCIIConfigLetter(value) || value >= '0' && value <= '9' {
		return true
	}

	return strings.ContainsRune("!#$%&'*+-.^_`|~", rune(value))
}
