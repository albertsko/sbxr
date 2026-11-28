package main

import (
	"errors"
	"fmt"
	"net/http"
	"time"
)

func main() {
	server := new(http.Server)
	server.Addr = ":80"
	server.ReadHeaderTimeout = 5 * time.Second
	server.Handler = http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte("sbxr port proxy test\n"))
	})

	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		panic(fmt.Errorf("serve test HTTP: %w", err))
	}
}
