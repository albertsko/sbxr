package main

import (
	"bufio"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"
)

func main() {
	if err := run(); err != nil {
		panic(err)
	}
}

func run() error {
	if len(os.Args) == 1 {
		return serveHTTP()
	}
	if len(os.Args) != 2 {
		return errors.New("usage: httpserver [stream|mark|check]")
	}

	switch os.Args[1] {
	case "stream":
		return stream()
	case "mark":
		return os.WriteFile("/exec-ok", []byte("ok"), 0o600)
	case "check":
		marker, err := os.ReadFile("/exec-ok")
		if err != nil {
			return fmt.Errorf("read exec marker: %w", err)
		}
		if string(marker) != "ok" {
			return fmt.Errorf("exec marker = %q, want ok", marker)
		}

		return nil
	default:
		return fmt.Errorf("unknown mode %q", os.Args[1])
	}
}

func serveHTTP() error {
	server := new(http.Server)
	server.Addr = ":80"
	server.ReadHeaderTimeout = 5 * time.Second
	server.Handler = http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("sbxr port proxy test\n"))
	})

	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve test HTTP: %w", err)
	}

	return nil
}

func stream() error {
	fmt.Println("SBXR_GUESTPROXY_STREAM_READY")

	scanner := bufio.NewScanner(os.Stdin)
	if scanner.Scan() {
		fmt.Println("SBXR_GUESTPROXY_ATTACH:" + scanner.Text())
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read stream input: %w", err)
	}

	return nil
}
