package daemon

import "testing"

func FuzzCompileEgressPolicy(f *testing.F) {
	f.Add("192.0.2.0/24", "192.0.2.64/26")
	f.Add("example.com", "*.example.com")
	f.Add("::/0", "::1")
	f.Add("", "")

	f.Fuzz(func(t *testing.T, allow, deny string) {
		effective := effectiveEgress([]string{allow}, []string{deny})

		policy, err := compileHostPolicy(effective, 1, nil)
		if err != nil {
			return
		}

		if policy == nil {
			t.Fatal("compileHostPolicy returned nil without an error")
		}
	})
}
