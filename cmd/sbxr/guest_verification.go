//go:build sbxr_guest_test

package main

import (
	"os"

	"github.com/albertsko/sbxr/internal/guestdist"
)

func init() {
	newGuestStore = func(cache, state string) *guestdist.Store {
		return guestdist.VerificationStore(cache, state, os.Getenv("SBXR_TEST_GUEST_REGISTRY"))
	}
}
