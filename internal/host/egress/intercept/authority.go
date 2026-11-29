package intercept

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/idna"
)

const maxRequestHeaderBytes = 64 << 10

var (
	errAuthority       = errors.New("invalid request authority")
	errConnection      = errors.New("unsupported connection metadata")
	errFraming         = errors.New("ambiguous request framing")
	errHeader          = errors.New("invalid request headers")
	errMethod          = errors.New("unsupported request method")
	errRequestTarget   = errors.New("unsupported request target")
	errRequestTrailers = errors.New("request trailers are not supported")
	errScheme          = errors.New("unsupported request scheme")
)

// ValidateAuthority checks that authority names the admitted HTTPS origin.
func ValidateAuthority(authority, sni string, destination netip.AddrPort) error {
	if !destination.IsValid() || destination.Port() != 443 {
		return errAuthority
	}

	if err := validateDNSName(sni); err != nil {
		return errAuthority
	}

	host, port, err := splitAuthority(authority)
	if err != nil {
		return errAuthority
	}

	if port != 443 || !strings.EqualFold(host, sni) {
		return errAuthority
	}

	return nil
}

// ValidateH1Head validates an unnormalized HTTP/1.1 request head.
func ValidateH1Head(head []byte, sni string, destination netip.AddrPort) error {
	parsed, err := parseH1Head(head)
	if err != nil {
		return err
	}

	return ValidateAuthority(parsed.authority, sni, destination)
}

// ValidateH2 validates HTTP/2 origin metadata retained by x/net/http2.
func ValidateH2(authority, scheme string, header http.Header, sni string, destination netip.AddrPort) error {
	if scheme != "https" {
		return errScheme
	}

	if authority == "" {
		return errAuthority
	}

	for name := range header {
		if strings.EqualFold(name, "Host") {
			return errAuthority
		}

		if strings.HasPrefix(name, ":") || !httpguts.ValidHeaderFieldName(name) {
			return errHeader
		}
	}

	if err := validateCommonHeaders(header); err != nil {
		return err
	}

	return ValidateAuthority(authority, sni, destination)
}

type h1Head struct {
	method      string
	target      string
	authority   string
	bodyLength  int64
	chunkedBody bool
}

func parseH1Head(head []byte) (h1Head, error) {
	if len(head) == 0 || len(head) > maxRequestHeaderBytes {
		return h1Head{}, errHeader
	}

	if !strings.HasSuffix(string(head), "\r\n\r\n") {
		return h1Head{}, errHeader
	}

	if containsBareLF(head) {
		return h1Head{}, errHeader
	}

	lines := strings.Split(string(head[:len(head)-4]), "\r\n")
	if len(lines) < 2 {
		return h1Head{}, errHeader
	}

	requestLine := strings.Split(lines[0], " ")
	if len(requestLine) != 3 || requestLine[0] == "" || requestLine[1] == "" || requestLine[2] != "HTTP/1.1" {
		return h1Head{}, errRequestTarget
	}

	if !httpguts.ValidHeaderFieldName(requestLine[0]) || requestLine[0] == http.MethodConnect {
		return h1Head{}, errMethod
	}

	if err := validateOriginTarget(requestLine[1]); err != nil {
		return h1Head{}, err
	}

	header := make(http.Header, len(lines)-1)
	hostCount := 0
	authority := ""

	for _, line := range lines[1:] {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			return h1Head{}, errHeader
		}

		name, value, ok := strings.Cut(line, ":")
		if !ok || !httpguts.ValidHeaderFieldName(name) {
			return h1Head{}, errHeader
		}

		value = strings.TrimSpace(value)
		if !httpguts.ValidHeaderFieldValue(value) {
			return h1Head{}, errHeader
		}

		if strings.EqualFold(name, "Host") {
			hostCount++
			authority = value
		}

		header.Add(name, value)
	}

	if hostCount != 1 || authority == "" {
		return h1Head{}, errAuthority
	}

	if err := validateCommonHeaders(header); err != nil {
		return h1Head{}, err
	}

	bodyLength, chunked, err := requestFraming(header)
	if err != nil {
		return h1Head{}, err
	}

	return h1Head{
		method:      requestLine[0],
		target:      requestLine[1],
		authority:   authority,
		bodyLength:  bodyLength,
		chunkedBody: chunked,
	}, nil
}

func splitAuthority(authority string) (string, uint16, error) {
	if authority == "" || strings.Contains(authority, "@") || !isASCII(authority) {
		return "", 0, errAuthority
	}

	host := authority
	port := uint16(443)

	if strings.Contains(authority, ":") {
		var (
			portText string
			err      error
		)

		host, portText, err = net.SplitHostPort(authority)
		if err != nil || portText == "" {
			return "", 0, errAuthority
		}

		n, err := strconv.ParseUint(portText, 10, 16)
		if err != nil || n == 0 {
			return "", 0, errAuthority
		}

		port = uint16(n)
	}

	if err := validateDNSName(host); err != nil {
		return "", 0, errAuthority
	}

	return host, port, nil
}

func validateDNSName(name string) error {
	if name == "" || len(name) > 253 || !isASCII(name) || strings.HasSuffix(name, ".") {
		return errAuthority
	}

	if _, err := netip.ParseAddr(name); err == nil {
		return errAuthority
	}

	ascii, err := idna.Lookup.ToASCII(name)
	if err != nil || !strings.EqualFold(ascii, name) {
		return errAuthority
	}

	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return errAuthority
		}

		for i := range len(label) {
			c := label[i]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' {
				continue
			}

			return errAuthority
		}
	}

	return nil
}

func validateOriginTarget(target string) error {
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return errRequestTarget
	}

	parsed, err := url.ParseRequestURI(target)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.Fragment != "" {
		return errRequestTarget
	}

	return nil
}

func validateCommonHeaders(header http.Header) error {
	if hasHeader(header, "Trailer") {
		return errRequestTrailers
	}

	if hasHeader(header, "Upgrade") || headerToken(header.Values("Connection"), "upgrade") {
		return errConnection
	}

	contentLength := valuesFold(header, "Content-Length")

	transferEncoding := valuesFold(header, "Transfer-Encoding")
	if len(contentLength) > 1 || len(transferEncoding) > 1 {
		return errFraming
	}

	if len(transferEncoding) > 0 && len(contentLength) > 0 {
		return errFraming
	}

	return nil
}

func requestFraming(header http.Header) (int64, bool, error) {
	if values := valuesFold(header, "Transfer-Encoding"); len(values) > 0 {
		if len(values) != 1 || !strings.EqualFold(strings.TrimSpace(values[0]), "chunked") {
			return 0, false, errFraming
		}

		return -1, true, nil
	}

	if values := valuesFold(header, "Content-Length"); len(values) > 0 {
		value := strings.TrimSpace(values[0])
		if value == "" || strings.HasPrefix(value, "+") || strings.HasPrefix(value, "-") {
			return 0, false, errFraming
		}

		length, err := strconv.ParseInt(value, 10, 63)
		if err != nil {
			return 0, false, errFraming
		}

		return length, false, nil
	}

	return 0, false, nil
}

func headerToken(values []string, target string) bool {
	for _, value := range values {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), target) {
				return true
			}
		}
	}

	return false
}

func hasHeader(header http.Header, target string) bool {
	for name := range header {
		if strings.EqualFold(name, target) {
			return true
		}
	}

	return false
}

func containsBareLF(value []byte) bool {
	for i, b := range value {
		if b == '\n' && (i == 0 || value[i-1] != '\r') {
			return true
		}
	}

	return false
}

func isASCII(value string) bool {
	for i := range len(value) {
		c := value[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
	}

	return true
}
