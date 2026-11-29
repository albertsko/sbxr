package creds

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"net/textproto"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

const (
	defaultMaxValueBytes = 16 << 10
	secretMarker         = "{secret}"
)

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
	if _, forbidden := forbiddenHeaders[lower]; forbidden {
		return "", errors.New("header field is reserved for routing or framing")
	}

	return textproto.CanonicalMIMEHeaderKey(value), nil
}

func validateTemplate(value string, maxValueBytes int) error {
	if strings.Count(value, secretMarker) != 1 {
		return errors.New("template must contain {secret} exactly once")
	}

	if len(value)-len(secretMarker)+1 > maxValueBytes {
		return errors.New("template cannot produce a value within the size limit")
	}

	prefix, suffix, _ := strings.Cut(value, secretMarker)
	if !validFieldValue([]byte(prefix)) || !validFieldValue([]byte(suffix)) {
		return errors.New("template contains an invalid header field value")
	}

	return nil
}

func renderValue(template string, secret []byte, maxValueBytes int) (string, error) {
	if len(secret) == 0 || len(secret) > maxValueBytes || !validFieldValue(secret) {
		return "", newFailure(codeInvalidValue)
	}

	prefix, suffix, found := strings.Cut(template, secretMarker)
	if !found || strings.Contains(suffix, secretMarker) {
		return "", newFailure(codeInvalidValue)
	}

	length := len(prefix) + len(secret) + len(suffix)
	if length > maxValueBytes {
		return "", newFailure(codeInvalidValue)
	}

	value := make([]byte, 0, length)
	value = append(value, prefix...)
	value = append(value, secret...)
	value = append(value, suffix...)

	if !validFieldValue(value) {
		clear(value)
		return "", newFailure(codeInvalidValue)
	}

	rendered := string(value)
	clear(value)

	return rendered, nil
}

func validFieldValue(value []byte) bool {
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}

	return true
}

func validateSourceValue(value []byte, maxValueBytes int) ([]byte, error) {
	if len(value) == 0 || len(value) > maxValueBytes || !validFieldValue(value) {
		return nil, newFailure(codeInvalidValue)
	}

	return bytes.Clone(value), nil
}

func trimOneLineEnding(value []byte) []byte {
	if bytes.HasSuffix(value, []byte("\r\n")) {
		return value[:len(value)-2]
	}

	return bytes.TrimSuffix(value, []byte("\n"))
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

func sourceFailure(err error) *Failure {
	if err == nil {
		return nil
	}

	if failure, ok := errors.AsType[*Failure](err); ok {
		return newFailure(failure.Code)
	}

	return newFailure(codeUnavailable)
}

func invalidRule(index int, reason string) error {
	return fmt.Errorf("credential rule %d is invalid: %s", index+1, reason)
}
