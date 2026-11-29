//go:build !darwin

package e2e

import "context"

func (*suite) configureHostTrust() error {
	return nil
}

func (*suite) cleanupHostTrust(context.Context) error {
	return nil
}
