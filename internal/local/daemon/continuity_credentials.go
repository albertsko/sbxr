package daemon

import (
	"fmt"
	"strconv"
)

// The caller holds actor.mu. A new revision also prevents a pre-sleep lookup from filling the new cache.
func (actor *host) invalidateContinuityCredentialsLocked() error {
	if actor.credentialManager == nil || actor.effective == nil || len(actor.effective.Credentials.Value) == 0 {
		return nil
	}

	rules, _, err := credentialRules(actor.effective.Credentials.Value)
	if err != nil {
		return err
	}

	next := actor.credentialGeneration + 1
	for index := range rules {
		rules[index].Revision += "/" + strconv.FormatUint(next, 10)
	}

	if err := actor.credentialManager.Replace(next, rules); err != nil {
		return fmt.Errorf("invalidate credentials after continuity change: %w", err)
	}

	actor.credentialGeneration = next
	for id, cancel := range actor.forwards {
		cancel()
		delete(actor.forwards, id)
	}

	return nil
}
