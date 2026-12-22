package commands

import (
	"context"
	"fmt"
	"strings"

	"github.com/ChocolateNao/darktide-mod-manager/internal/appupdate"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/spf13/cobra"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

// selfUpdater is the part of the updater the update command drives. It is an
// interface so tests can exercise the command without touching the network or
// replacing the running executable.
type selfUpdater interface {
	CurrentVersion() string
	Check(ctx context.Context) (*updater.Release, error)
	DownloadAndInstall(ctx context.Context) error
	Restart(ctx context.Context) error
}

// newSelfUpdater is a variable so a test can swap the updater; production
// builds the real GitHub-backed one.
var newSelfUpdater = func(version string) (selfUpdater, error) {
	return appupdate.NewCLI(version)
}

type selfUpdateView struct {
	CurrentVersion string `json:"current_version"`
	Version        string `json:"version,omitempty"`
	Name           string `json:"name,omitempty"`
	PublishedAt    string `json:"published_at,omitempty"`
	Notes          string `json:"release_notes,omitempty"`
	Available      bool   `json:"available"`
}

func newUpdateCommand(s *session) *cobra.Command {
	var checkOnly bool

	command := &cobra.Command{
		Use:     "update",
		Aliases: []string{"upgrade", "self-update"},
		Short:   "Check for and install a newer dmm",
		Long: "Check GitHub Releases for a newer version of the command line tool.\n\n" +
			"By default a newer release is downloaded, verified against the published\n" +
			"SHA-256 checksum and installed by replacing this executable. A helper\n" +
			"process waits for dmm to exit and then starts the new version.\n\n" +
			"Use --check to report whether an update is available without\n" +
			"downloading or replacing anything.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			up, err := newSelfUpdater(api.Version)
			if err != nil {
				return err
			}

			ctx := cmd.Context()

			release, err := up.Check(ctx)
			if err != nil {
				return err
			}

			current := up.CurrentVersion()

			view := selfUpdateView{CurrentVersion: current, Available: release != nil}
			if release != nil {
				view.Version = release.Version
				view.Name = release.Name
				view.PublishedAt = formatStamp(release.PublishedAt)
				view.Notes = release.Notes
			}

			if release == nil || checkOnly {
				if s.opts.asJSON {
					return writeJSON(s.env.Out, view)
				}

				if release == nil {
					_, err = fmt.Fprintf(s.env.Out, "dmm %s is up to date\n", current)
					return err
				}

				_, err = fmt.Fprintf(s.env.Out,
					"update available: %s (installed %s)\n", release.Version, current)

				return err
			}

			if err := requireReleaseChecksum(release); err != nil {
				return err
			}

			if err := up.DownloadAndInstall(ctx); err != nil {
				return err
			}

			if err := up.Restart(ctx); err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]any{
					"current_version": current,
					"version":         release.Version,
					"updated":         true,
					"restarting":      true,
				})
			}

			_, err = fmt.Fprintf(s.env.Out, "updated to %s; restarting dmm\n", release.Version)

			return err
		},
	}

	command.Flags().BoolVar(&checkOnly, "check", false,
		"report whether an update is available without installing it")

	return command
}

func requireReleaseChecksum(release *updater.Release) error {
	if release == nil || release.Verification == nil ||
		strings.ToLower(strings.TrimSpace(release.Verification.DigestAlgo)) != "sha256" ||
		len(release.Verification.Digest) == 0 {
		version := ""
		if release != nil {
			version = release.Version
		}

		return fmt.Errorf(
			"release %s has no SHA-256 checksum; refusing an unverified update",
			version,
		)
	}

	return nil
}
