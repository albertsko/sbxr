package creds

import (
	"strings"
	"testing"
)

func FuzzCredentialDomain(f *testing.F) {
	for _, seed := range []string{
		testDomain,
		"EXAMPLE.COM.",
		"xn--bcher-kva.example",
		"",
		"*.example.com",
		"127.0.0.1",
		"bücher.example",
		"example.com:443",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 2048 {
			return
		}

		canonical, err := canonicalDomain(input)
		if err != nil {
			return
		}

		if canonical == "" ||
			canonical != strings.ToLower(canonical) ||
			strings.HasSuffix(canonical, ".") ||
			len(canonical) > 253 ||
			!isASCII(canonical) {
			t.Fatalf("accepted domain has a noncanonical result %q", canonical)
		}

		again, err := canonicalDomain(canonical)
		if err != nil || again != canonical {
			t.Fatalf("canonical domain is not stable: %q, %v", again, err)
		}
	})
}

func FuzzCredentialHeader(f *testing.F) {
	for _, seed := range []string{
		testAuthorizationHeader,
		"X-Api-Key",
		"Host",
		"Content-Length",
		":authority",
		"bad header",
		"",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 4096 {
			return
		}

		canonical, err := canonicalHeader(input)
		if err != nil {
			return
		}

		if canonical == "" {
			t.Fatal("accepted header is empty")
		}

		if _, forbidden := forbiddenHeaders[strings.ToLower(canonical)]; forbidden {
			t.Fatalf("accepted forbidden header %q", canonical)
		}

		again, err := canonicalHeader(canonical)
		if err != nil || again != canonical {
			t.Fatalf("canonical header is not stable: %q, %v", again, err)
		}
	})
}

func FuzzCredentialTemplate(f *testing.F) {
	for _, seed := range []string{
		testBearerTemplate,
		"{secret}",
		"prefix-{secret}-suffix",
		"missing",
		"{secret}{secret}",
		"Bearer {secret}\r\nInjected: yes",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 64<<10 {
			return
		}

		if err := validateTemplate(input, defaultMaxValueBytes); err != nil {
			return
		}

		if strings.Count(input, secretMarker) != 1 {
			t.Fatalf("accepted template has %d markers", strings.Count(input, secretMarker))
		}

		rendered, err := renderValue(input, []byte("secret"), defaultMaxValueBytes)
		if err != nil {
			t.Fatalf("accepted template did not render: %v", err)
		}

		if len(rendered) > defaultMaxValueBytes || !validFieldValue([]byte(rendered)) {
			t.Fatalf("accepted template rendered an invalid field value")
		}
	})
}
