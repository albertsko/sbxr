package egress

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strings"
)

var (
	domainLabel = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")
	envName     = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]*$")
)

func validDomain(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}

	if len(s) > 253 || s == "" {
		return false
	}

	for label := range strings.SplitSeq(s, ".") {
		if !domainLabel.MatchString(label) {
			return false
		}
	}

	return true
}

func loadPolicy(path string) (policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return policy{}, fmt.Errorf("read policy: %w", err)
	}

	var p policy

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&p); err != nil {
		return policy{}, fmt.Errorf("decode policy: %w", err)
	}

	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return policy{}, errors.New("expected one policy object")
	}

	for _, rules := range [][]string{p.Allow, p.Deny} {
		for _, r := range rules {
			if _, err := netip.ParsePrefix(r); err == nil {
				continue
			}

			if !validDomain(strings.TrimPrefix(r, "*.")) {
				return policy{}, fmt.Errorf("invalid domain or IP range %q", r)
			}
		}
	}

	for _, c := range p.Credentials {
		if !validDomain(c.Domain) || c.Placeholder == "" || (c.Environment == "") == (c.KeychainAccount == "") || c.Environment != "" && !envName.MatchString(c.Environment) {
			return policy{}, errors.New("credential needs an exact domain, a placeholder and one secret reference")
		}
	}

	return p, nil
}
