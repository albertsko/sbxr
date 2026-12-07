// Package proto defines host-to-guest installation records.
package proto

// Layer describes a verified compressed blob in manifest order.
type Layer struct {
	Digest    string
	DiffID    string
	MediaType string
	Size      int64
}
