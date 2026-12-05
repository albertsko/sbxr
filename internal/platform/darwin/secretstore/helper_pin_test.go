package secretstore

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

func TestHelperPinMatchesMise(t *testing.T) {
	t.Parallel()

	config, err := os.ReadFile("../../../../mise.toml")
	if err != nil {
		t.Fatal(err)
	}

	for _, pin := range []struct {
		name string
		want string
	}{
		{"SBXR_KEYCHAIN_HELPER_VERSION", helperVersion},
		{"SBXR_KEYCHAIN_HELPER_PROTOCOL", strconv.Itoa(helperProtocol)},
		{"SBXR_KEYCHAIN_HELPER_SHA256_DARWIN_ARM64", helperSHA256},
	} {
		t.Run(pin.name, func(t *testing.T) {
			t.Parallel()

			pattern := `(?m)^` + regexp.QuoteMeta(pin.name) + `\s*=\s*"([^"]*)"\s*$`

			matches := regexp.MustCompile(pattern).FindAllSubmatch(config, -1)
			if len(matches) != 1 {
				t.Fatalf("want exactly one %s pin in mise.toml, got %d", pin.name, len(matches))
			}

			if got := string(matches[0][1]); got != pin.want {
				t.Errorf("mise.toml %s = %q, Go pin = %q", pin.name, got, pin.want)
			}
		})
	}
}
