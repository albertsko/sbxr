package vm

import (
	"errors"
	"fmt"
	"net/netip"
	"net/textproto"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const secretMarker = "{secret}"

var secretNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidateSecretName checks a stored secret name.
func ValidateSecretName(name string) error {
	if !secretNamePattern.MatchString(name) {
		return errors.New(
			"secret name must be 1-63 lowercase letters, digits, underscores or hyphens, " +
				"starting with a letter or digit",
		)
	}

	return nil
}

// Normalized validates a credential and supplies defaults without changing the saved value.
func (c Credential) Normalized() (Credential, error) {
	if err := ValidateSecretName(c.Secret); err != nil {
		return Credential{}, err
	}

	if c.Header == "" {
		c.Header = "Authorization"
	}

	if c.Template == "" {
		c.Template = "Bearer {secret}"
	}

	var err error

	c.Host, err = canonicalDomain(c.Host)
	if err != nil {
		return Credential{}, fmt.Errorf("credential host: %w", err)
	}

	c.Header, err = canonicalHeader(c.Header)
	if err != nil {
		return Credential{}, fmt.Errorf("credential header: %w", err)
	}

	if err := validateTemplate(c.Template); err != nil {
		return Credential{}, err
	}

	return c, nil
}

var forbiddenHeaders = map[string]struct{}{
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

func canonicalDomain(value string) (string, error) {
	if value == "" || !isASCII(value) {
		return "", errors.New("domain must be a nonempty ASCII DNS name")
	}

	if strings.ContainsAny(value, "*:/?#[]@") {
		return "", errors.New("domain must not contain a wildcard, port, or URL syntax")
	}

	if value != strings.ToLower(value) || strings.HasSuffix(value, ".") {
		return "", errors.New("domain must be lowercase without a trailing dot")
	}

	if _, err := netip.ParseAddr(value); err == nil {
		return "", errors.New("domain must not be an IP address")
	}

	canonical := value
	if len(canonical) > 253 {
		return "", errors.New("domain exceeds the DNS length limit")
	}

	for label := range strings.SplitSeq(canonical, ".") {
		if err := validateDNSLabel(label); err != nil {
			return "", err
		}
	}

	ascii, err := idna.Lookup.ToASCII(canonical)
	if err != nil || ascii != canonical {
		return "", errors.New("domain contains an invalid IDNA A-label")
	}

	return canonical, nil
}

func validateDNSLabel(label string) error {
	if label == "" {
		return errors.New("domain has an empty label")
	}

	if len(label) > 63 {
		return errors.New("domain label exceeds the DNS length limit")
	}

	for index := range len(label) {
		character := label[index]
		if isASCIILetter(character) || character >= '0' && character <= '9' {
			continue
		}

		if character != '-' || index == 0 || index == len(label)-1 {
			return errors.New("domain label is invalid")
		}
	}

	return nil
}

func canonicalHeader(value string) (string, error) {
	if value == "" || !isASCII(value) {
		return "", errors.New("header must be a nonempty ASCII field name")
	}

	for index := range len(value) {
		if !isHeaderTokenByte(value[index]) {
			return "", errors.New("header field name is invalid")
		}
	}

	lower := strings.ToLower(value)
	if _, forbidden := forbiddenHeaders[lower]; forbidden || strings.HasPrefix(lower, "proxy-") {
		return "", errors.New("header field is reserved for routing or framing")
	}

	return textproto.CanonicalMIMEHeaderKey(value), nil
}

func validateTemplate(value string) error {
	if strings.Count(value, secretMarker) != 1 {
		return errors.New("template must contain {secret} exactly once")
	}

	if len(value) > 32<<10 {
		return errors.New("template exceeds 32 KiB")
	}

	prefix, suffix, _ := strings.Cut(value, secretMarker)
	if !validFieldValue([]byte(prefix)) || !validFieldValue([]byte(suffix)) {
		return errors.New("template contains an invalid header field value")
	}

	return nil
}

func validFieldValue(value []byte) bool {
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}

	return true
}

func isASCII(value string) bool {
	return utf8.ValidString(value) && len(value) == utf8.RuneCountInString(value)
}

func isASCIILetter(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z'
}

func isHeaderTokenByte(value byte) bool {
	if isASCIILetter(value) || value >= '0' && value <= '9' {
		return true
	}

	return strings.ContainsRune("!#$%&'*+-.^_`|~", rune(value))
}
