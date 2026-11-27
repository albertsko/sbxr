package integration_test

import (
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestRyukAndPublishedPort(t *testing.T) {
	if os.Getenv("TESTCONTAINERS_RYUK_DISABLED") == "true" {
		t.Fatal("this test requires Ryuk")
	}
	ctx := t.Context()
	container, err := testcontainers.Run(ctx, "busybox:1.37",
		testcontainers.WithCmd("sh", "-ec", "echo ready >/tmp/index.html; exec httpd -f -p 8080 -h /tmp"),
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("8080/tcp").WithStartupTimeout(time.Minute)),
	)
	if err != nil {
		t.Fatal(err)
	}
	testcontainers.CleanupContainer(t, container)
	endpoint, err := container.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || strings.TrimSpace(string(data)) != "ready" {
		t.Fatalf("published endpoint: %q, %v", data, err)
	}
}

func TestPublishedUDP(t *testing.T) {
	ctx := t.Context()
	c, err := testcontainers.Run(ctx, "busybox:1.37", testcontainers.WithCmd("udpsvd", "0.0.0.0", "9999", "cat"), testcontainers.WithExposedPorts("9999/udp"))
	if err != nil {
		t.Fatal(err)
	}
	testcontainers.CleanupContainer(t, c)
	port, err := c.MappedPort(ctx, "9999/udp")
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			until := time.Now().Add(15 * time.Second)
			for time.Now().Before(until) {
				conn, err := net.DialTimeout("udp", net.JoinHostPort(host, port.Port()), time.Second)
				if err != nil {
					t.Fatal(err)
				}
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				_, err = conn.Write([]byte("published UDP"))
				var buf [64]byte
				n, readErr := conn.Read(buf[:])
				_ = conn.Close()
				if err == nil && readErr == nil && string(buf[:n]) == "published UDP" {
					return
				}
				time.Sleep(200 * time.Millisecond)
			}
			t.Fatal("no reply from published UDP echo service")
		})
	}
}
