// Command probe runs inside a minimal guest with no system trust store.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	if _, ok := os.LookupEnv("SBXR_TEST_TOKEN"); ok {
		panic("host credential reached the guest environment")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	target := os.Args[2]
	switch os.Args[1] {
	case "deny-ip":
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp4", target)
		if err == nil {
			_ = conn.Close()
			panic("connected without a DNS grant")
		}
	case "deny-name":
		_, err := net.DefaultResolver.LookupIP(ctx, "ip4", target)
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) || dnsErr.Timeout() {
			panic("expected DNS rejection")
		}
	case "get":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+target, nil)
		if err != nil {
			panic(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			panic(err)
		}
		defer resp.Body.Close()
		fmt.Println(resp.StatusCode)
		if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
			panic(err)
		}
	default:
		panic("unknown probe")
	}
}
