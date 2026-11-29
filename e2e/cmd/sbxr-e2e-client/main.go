package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/albertsko/sbxr/e2e/internal/testclient"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "sbxr-e2e-client: %v\n", err)

		os.Exit(1)
	}
}

func run() error {
	mode := flag.String("mode", "", "client mode")
	address := flag.String("address", "", "network address")
	name := flag.String("name", "", "TLS server name")
	host := flag.String("host", "", "HTTP Host header")
	path := flag.String("path", "/", "HTTP request path")
	caPath := flag.String("ca", "/test-ca.pem", "test CA path")
	ech := flag.Bool("ech", false, "send a ClientHello with hard-coded ECH")
	cidValue := flag.String("cid", "2", "vsock CID")
	portValue := flag.String("port", "0", "vsock port")
	payload := flag.String("payload", "", "probe payload")
	timeout := flag.Duration("timeout", 3*time.Second, "operation timeout")
	listen := flag.String("listen", "", "listen until terminated")

	flag.Parse()

	if *listen != "" {
		return listenUntilSignal(*listen)
	}

	if *mode == "" {
		return errors.New("-mode is required")
	}

	var caPEM []byte

	if *caPath != "" {
		var err error

		caPEM, err = os.ReadFile(*caPath)
		if err != nil {
			return fmt.Errorf("read test CA: %w", err)
		}
	}

	cid, err := testclient.ParseUint32(*cidValue, "CID")
	if err != nil {
		return fmt.Errorf("parse vsock CID: %w", err)
	}

	port, err := testclient.ParseUint32(*portValue, "port")
	if err != nil {
		return fmt.Errorf("parse vsock port: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	result, err := testclient.Run(ctx, testclient.Options{
		Mode:    *mode,
		Address: *address,
		Name:    *name,
		Host:    *host,
		Path:    *path,
		CAPEM:   caPEM,
		ECH:     *ech,
		CID:     cid,
		Port:    port,
		Payload: *payload,
	})
	if err != nil {
		return fmt.Errorf("run client: %w", err)
	}

	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return fmt.Errorf("encode result: %w", err)
	}

	return nil
}

func listenUntilSignal(address string) error {
	listenConfig := net.ListenConfig{}

	listener, err := listenConfig.Listen(context.Background(), "tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	defer func() {
		_ = listener.Close()
	}()

	if _, err := fmt.Fprintln(os.Stdout, "READY"); err != nil {
		return fmt.Errorf("report listener readiness: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	<-ctx.Done()

	return nil
}
