package classify

import "errors"

const maxInputSize = 16 << 10

var (
	// ErrIncomplete indicates that more bytes may complete the message.
	ErrIncomplete = errors.New("classification input is incomplete")
	// ErrNotTLS indicates that the input is not a supported TLS ClientHello.
	ErrNotTLS = errors.New("input is not a TLS ClientHello")
	// ErrNotHTTP indicates that the input is not a supported HTTP/1.x request.
	ErrNotHTTP = errors.New("input is not an HTTP/1.x request")
)
