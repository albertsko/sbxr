package classify

import (
	"bytes"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	headerTerminator = []byte("\r\n\r\n")
	lineTerminator   = []byte("\r\n")
)

// HTTPHost returns the host from an HTTP/1.x request line and Host header.
func HTTPHost(b []byte) (string, error) {
	if len(b) == 0 {
		return "", ErrIncomplete
	}

	input := b
	if len(input) > maxInputSize {
		input = input[:maxInputSize]
	}

	headerEnd := bytes.Index(input, headerTerminator)
	if headerEnd < 0 {
		if hasBareLineFeed(input) {
			return "", ErrNotHTTP
		}

		if len(b) >= maxInputSize {
			return "", ErrNotHTTP
		}

		return "", ErrIncomplete
	}

	requestLineEnd := bytes.Index(input[:headerEnd+len(lineTerminator)], lineTerminator)
	if requestLineEnd < 0 {
		return "", ErrNotHTTP
	}

	method, target, version, ok := parseRequestLine(input[:requestLineEnd])
	if !ok {
		return "", ErrNotHTTP
	}

	targetAuthority, targetHasAuthority, scheme, ok := parseRequestTarget(method, target)
	if !ok {
		return "", ErrNotHTTP
	}

	var headers []byte
	if requestLineEnd != headerEnd {
		headers = input[requestLineEnd+len(lineTerminator) : headerEnd]
	}

	hostAuthority, hostSeen, ok := parseHostHeader(headers)
	if !ok {
		return "", ErrNotHTTP
	}

	if version == "HTTP/1.1" && !hostSeen {
		return "", ErrNotHTTP
	}

	if !targetHasAuthority {
		if !hostSeen {
			return "", nil
		}

		return hostAuthority.host, nil
	}

	if hostSeen && !authoritiesEqual(targetAuthority, hostAuthority, scheme) {
		return "", ErrNotHTTP
	}

	return targetAuthority.host, nil
}

func parseHostHeader(headers []byte) (host authority, found, ok bool) {
	if len(headers) == 0 {
		return authority{}, false, true
	}

	for line := range bytes.SplitSeq(headers, lineTerminator) {
		name, value, valid := parseHeader(line)
		if !valid {
			return authority{}, false, false
		}

		if !bytes.EqualFold(name, []byte("host")) {
			continue
		}

		if found {
			return authority{}, false, false
		}

		host, valid = parseAuthority(string(value))
		if !valid {
			return authority{}, false, false
		}

		found = true
	}

	return host, found, true
}

func hasBareLineFeed(b []byte) bool {
	for i, c := range b {
		if c == '\n' && (i == 0 || b[i-1] != '\r') {
			return true
		}
	}

	return false
}

func parseRequestLine(line []byte) (method, target, version string, ok bool) {
	methodBytes, rest, ok := bytes.Cut(line, []byte{' '})
	if !ok || !validToken(methodBytes) {
		return "", "", "", false
	}

	targetBytes, versionBytes, ok := bytes.Cut(rest, []byte{' '})
	if !ok || len(targetBytes) == 0 || bytes.ContainsAny(versionBytes, " \t") {
		return "", "", "", false
	}

	if bytes.IndexFunc(targetBytes, invalidRequestTargetByte) >= 0 {
		return "", "", "", false
	}

	version = string(versionBytes)
	if version != "HTTP/1.0" && version != "HTTP/1.1" {
		return "", "", "", false
	}

	return string(methodBytes), string(targetBytes), version, true
}

func invalidRequestTargetByte(r rune) bool {
	return r <= ' ' || r == 0x7f
}

func parseRequestTarget(method, target string) (result authority, hasAuthority bool, scheme string, ok bool) {
	lowerTarget := strings.ToLower(target)
	if strings.HasPrefix(lowerTarget, "http://") || strings.HasPrefix(lowerTarget, "https://") {
		parsed, err := url.ParseRequestURI(target)
		if err != nil || parsed.User != nil || parsed.Host == "" {
			return authority{}, false, "", false
		}

		scheme = strings.ToLower(parsed.Scheme)
		if scheme != "http" && scheme != "https" {
			return authority{}, false, "", false
		}

		result, ok = parseAuthority(parsed.Host)

		return result, true, scheme, ok
	}

	if method == "CONNECT" {
		result, ok = parseAuthority(target)
		if !ok || !result.hasPort {
			return authority{}, false, "", false
		}

		return result, true, "", true
	}

	if target == "*" || strings.HasPrefix(target, "/") {
		return authority{}, false, "", true
	}

	return authority{}, false, "", false
}

func parseHeader(line []byte) (name, value []byte, ok bool) {
	if len(line) == 0 || line[0] == ' ' || line[0] == '\t' {
		return nil, nil, false
	}

	name, value, ok = bytes.Cut(line, []byte{':'})
	if !ok || !validToken(name) || !validHeaderValue(value) {
		return nil, nil, false
	}

	return name, bytes.Trim(value, " \t"), true
}

func validHeaderValue(value []byte) bool {
	for _, c := range value {
		if c == '\t' || c >= ' ' && c != 0x7f {
			continue
		}

		return false
	}

	return true
}

func validToken(token []byte) bool {
	if len(token) == 0 {
		return false
	}

	for _, c := range token {
		if !tokenByte(c) {
			return false
		}
	}

	return true
}

func tokenByte(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}

	return strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))
}

type authority struct {
	host    string
	port    uint16
	hasPort bool
}

func parseAuthority(text string) (authority, bool) {
	if text == "" || !utf8.ValidString(text) || strings.ContainsAny(text, "/?#@,") {
		return authority{}, false
	}

	if strings.HasPrefix(text, "[") {
		return parseBracketedAuthority(text)
	}

	if strings.Count(text, ":") > 1 {
		return authority{}, false
	}

	host := text

	var port uint16

	hasPort := false

	if strings.Contains(text, ":") {
		var portText string

		host, portText, _ = strings.Cut(text, ":")

		var ok bool

		port, ok = parsePort(portText)
		if !ok {
			return authority{}, false
		}

		hasPort = true
	}

	if !validHost(host) {
		return authority{}, false
	}

	return authority{host: canonicalHost(host), port: port, hasPort: hasPort}, true
}

func parseBracketedAuthority(text string) (authority, bool) {
	end := strings.IndexByte(text, ']')
	if end < 0 {
		return authority{}, false
	}

	addr, err := netip.ParseAddr(text[1:end])
	if err != nil || !addr.Is6() || addr.Zone() != "" {
		return authority{}, false
	}

	remainder := text[end+1:]
	if remainder == "" {
		return authority{host: addr.Unmap().String(), port: 0, hasPort: false}, true
	}

	if !strings.HasPrefix(remainder, ":") {
		return authority{}, false
	}

	port, ok := parsePort(strings.TrimPrefix(remainder, ":"))
	if !ok {
		return authority{}, false
	}

	return authority{host: addr.Unmap().String(), port: port, hasPort: true}, true
}

func parsePort(text string) (uint16, bool) {
	if text == "" {
		return 0, false
	}

	for _, c := range []byte(text) {
		if c < '0' || c > '9' {
			return 0, false
		}
	}

	value, err := strconv.ParseUint(text, 10, 16)
	if err != nil {
		return 0, false
	}

	return uint16(value), true
}

func validHost(host string) bool {
	if host == "" {
		return false
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == "" && !addr.Is6()
	}

	if numericHost(host) {
		return false
	}

	for _, r := range host {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("[]:", r) {
			return false
		}
	}

	return true
}

func numericHost(host string) bool {
	hasDot := false

	for _, c := range []byte(host) {
		if c == '.' {
			hasDot = true
			continue
		}

		if c < '0' || c > '9' {
			return false
		}
	}

	return hasDot
}

func canonicalHost(host string) string {
	addr, err := netip.ParseAddr(host)
	if err == nil {
		return addr.Unmap().String()
	}

	return host
}

func authoritiesEqual(a, b authority, scheme string) bool {
	aHost := strings.TrimSuffix(a.host, ".")

	bHost := strings.TrimSuffix(b.host, ".")
	if !strings.EqualFold(aHost, bHost) {
		return false
	}

	aPort, aHasPort := effectivePort(a, scheme)
	bPort, bHasPort := effectivePort(b, scheme)

	return aHasPort == bHasPort && (!aHasPort || aPort == bPort)
}

func effectivePort(value authority, scheme string) (uint16, bool) {
	if value.hasPort {
		return value.port, true
	}

	switch scheme {
	case "http":
		return 80, true
	case "https":
		return 443, true
	default:
		return 0, false
	}
}
