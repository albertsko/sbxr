package network

import (
	"context"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/albertsko/sbxr/internal/host/secrets"
	"github.com/albertsko/sbxr/internal/vm"
)

func credentialHandler(
	rule vm.Credential,
	read func(context.Context, string) ([]byte, error),
	transport *http.Transport,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != rule.Host || r.URL.Host != "" && r.URL.Host != rule.Host {
			http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest)
			return
		}

		if r.Method == http.MethodConnect {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}

		if _, present := r.Header["Upgrade"]; present || connectionToken(r.Header, "upgrade") {
			http.Error(w, "Bad Request", http.StatusBadRequest)
			return
		}

		value, err := read(r.Context(), rule.Secret)
		if err != nil || secrets.ValidateValue(value) != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}

		rendered := strings.Replace(rule.Template, "{secret}", string(value), 1)
		if len(rendered) > 32<<10 || !credentialFieldValue(rendered) {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}

		request := r.Clone(r.Context())
		request.RequestURI = ""
		request.URL.Scheme = "https"
		request.URL.Host = rule.Host
		request.URL.User = nil
		request.Close = false
		request.Trailer = nil
		stripCredentialHopHeaders(request.Header)
		request.Header.Set(rule.Header, rendered)

		response, err := transport.RoundTrip(request)
		if err != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()

		stripCredentialHopHeaders(response.Header)

		maps.Copy(w.Header(), response.Header)

		w.WriteHeader(response.StatusCode)

		if err := http.NewResponseController(w).Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
		// Flush each copy to preserve streaming, including upstreams without a content length.
		writer := credentialResponseWriter{ResponseWriter: w}
		if _, err := io.Copy(writer, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

func connectionToken(header http.Header, token string) bool {
	for _, value := range header.Values("Connection") {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}

	return false
}

func stripCredentialHopHeaders(header http.Header) {
	for _, value := range header.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}

	for _, name := range []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}

	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "proxy-") {
			delete(header, name)
		}
	}
}

func credentialFieldValue(value string) bool {
	for _, b := range []byte(value) {
		if b < 0x20 || b == 0x7f {
			return false
		}
	}

	return true
}

type credentialResponseWriter struct{ http.ResponseWriter }

func (w credentialResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
	}

	return n, err //nolint:wrapcheck // Preserve the writer error for io.Copy.
}
