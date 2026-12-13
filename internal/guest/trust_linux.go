package guest

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/albertsko/sbxr/internal/proto"
)

// Use a volatile bundle so neither VM backups nor subsequent boots inherit trust.
func trustBootCA(req *proto.Request) error {
	const bundle = "/run/sbxr-ca.pem"

	f, err := os.OpenFile(bundle, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec // Public certificates must be readable by the workload.
	if err != nil {
		return fmt.Errorf("create CA bundle: %w", err)
	}
	defer func() { _ = f.Close() }()

	base, err := os.Open("/etc/ssl/certs/ca-certificates.crt")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read guest trust: %w", err)
	}

	if err == nil {
		defer func() { _ = base.Close() }()

		if _, err := io.Copy(f, io.LimitReader(base, 16<<20)); err != nil {
			return fmt.Errorf("copy guest trust: %w", err)
		}
	}

	if _, err := fmt.Fprintf(f, "\n%s", req.CA); err != nil {
		return fmt.Errorf("install public boot CA: %w", err)
	}

	req.Env = append(req.Env, "SSL_CERT_FILE="+bundle, "CURL_CA_BUNDLE="+bundle, "REQUESTS_CA_BUNDLE="+bundle)

	return nil
}
