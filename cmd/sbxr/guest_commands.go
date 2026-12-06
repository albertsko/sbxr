package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/albertsko/sbxr/internal/guestdist"
	localcli "github.com/albertsko/sbxr/internal/local/cli"
)

var guestDigest, guestVersion string // Set together by release linker flags.

var newGuestStore = guestdist.NewStore

func releaseGuest(version, digest string) (guestdist.Ref, error) {
	if version == "" && digest == "" {
		return guestdist.Ref{}, nil
	}

	ref := guestdist.Ref{Version: version, Compatibility: guestdist.Compatibility, Digest: digest}
	if version == "" || digest == "" {
		return guestdist.Ref{}, errors.New("incomplete compiled guest identity")
	}
	// Use a syntactic validator without consulting the user's selection.
	if !guestdist.ValidRef(ref) {
		return guestdist.Ref{}, errors.New("invalid compiled guest identity")
	}

	return ref, nil
}

func newGuestCommand(deps *commandDeps, flags *globalFlags) *cobra.Command {
	command := &cobra.Command{ //nolint:exhaustruct_v5 // Only relevant Cobra fields.
		Use: "guest", Short: "Manage verified guest releases",
	}
	command.AddCommand(&cobra.Command{ //nolint:exhaustruct_v5 // Only relevant Cobra fields.
		Use: "upgrade", Short: "Select the newest compatible guest for future boots", Args: exactArgs(0),
		RunE: func(command *cobra.Command, _ []string) error {
			builtin, err := releaseGuest(guestVersion, guestDigest)
			if err != nil {
				return err
			}

			if builtin.Digest == "" {
				return errors.New("guest upgrade requires a release binary")
			}

			dirs, err := deps.directories()
			if err != nil {
				return err
			}

			ref, changed, err := newGuestStore(dirs.Cache, dirs.State).Upgrade(command.Context(), builtin)
			if err != nil {
				return fmt.Errorf("upgrade guest: %w", err)
			}

			message := ref.Version + " " + ref.Digest
			if !changed {
				message = "already current: " + message
			}

			return renderData(deps, flags, ref, func(display localcli.Renderer) error {
				return display.Table([]string{"GUEST"}, [][]string{{message}})
			})
		},
	})

	return command
}

func doctorGuest(ctx context.Context, store *guestdist.Store, builtin guestdist.Ref) localcli.DoctorCheck {
	check := localcli.DoctorCheck{
		Name: "guest", Status: localcli.CheckPass, Detail: "", Remediation: "",
	}
	if builtin.Digest == "" {
		check.Status, check.Detail = localcli.CheckSkipped, "development binary uses local guest files"
		return check
	}

	check.Detail = fmt.Sprintf("built-in %s %s linux/%s", builtin.Version, builtin.Digest, runtime.GOARCH)

	current, err := store.Current(builtin)
	if err == nil {
		check.Detail += fmt.Sprintf("; selected %s %s", current.Version, current.Digest)
		_, err = store.Cached(ctx, current)
	}

	if err != nil {
		check.Status = localcli.CheckFail
		check.Detail += "; " + strings.TrimSpace(err.Error())
		check.Remediation = "restore the guest cache or start a host VM while online"

		return check
	}

	check.Detail += "; cache verified"

	return check
}
