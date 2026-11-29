package main

import "testing"

func FuzzParseEgressRuleArgument(f *testing.F) {
	for _, seed := range []string{
		"example.com",
		"*.example.com",
		"192.0.2.1",
		"2001:db8::1",
		"192.0.2.0/24",
		"2001:db8::/32",
		"",
		"https://example.com",
		"example.com/path",
		"*.example.com?",
	} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		rule, err := parseEgressRuleArgument(input)
		if err != nil {
			if rule != "" {
				t.Errorf("rejected input returned rule %q", rule)
			}

			return
		}

		if string(rule) != input {
			t.Errorf("accepted rule = %q, want exact input %q", rule, input)
		}

		repeated, err := parseEgressRuleArgument(string(rule))
		if err != nil {
			t.Fatalf("accepted rule failed on second parse: %v", err)
		}

		if repeated != rule {
			t.Errorf("second parse = %q, want %q", repeated, rule)
		}
	})
}
