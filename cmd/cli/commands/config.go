package commands

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/ChocolateNao/darktide-mod-manager/internal/platform"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/domain"
	"github.com/spf13/cobra"
)

func newConfigCommand(s *session) *cobra.Command {
	group := &cobra.Command{
		Use:   "config",
		Short: "Read and change the settings",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	group.AddCommand(
		newConfigShowCommand(s),
		newConfigGetCommand(s),
		newConfigSetCommand(s),
		newConfigEditCommand(s),
		newConfigPathCommand(s),
		newConfigOpenCommand(s),
		newConfigKeysCommand(s),
		newConfigPathsCommand(s),
		newConfigResetCommand(s),
	)

	return group
}

func newConfigShowCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Print the whole settings file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			path, err := client.ConfigPath()
			if err != nil {
				return err
			}

			cfg, err := client.GetConfig(cmd.Context())
			if err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, cfg)
			}

			fmt.Fprintf(s.env.Out, "# %s\n", path)
			// The decoded configuration is printed deliberately: this shows what the
			// manager believes, defaults and all.
			return writeJSON(s.env.Out, cfg)
		},
	}
}

func newConfigGetCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "get <key>",
		Short: "Read one setting",
		Long: "Read one setting by its dotted key, for example:\n" +
			"  dmm config get cache.max_size_gb\n" +
			"  dmm config get sources.nexus.enabled",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			value, err := client.GetConfigValue(cmd.Context(), args[0])
			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(s.env.Out, value)

			return err
		},
	}
}

func newConfigSetCommand(s *session) *cobra.Command {
	command := &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Change one setting",
		Long: "Change one setting by its dotted key.\n\n" +
			"Run `dmm config show` for the whole shape, and note that a source's\n" +
			"api_key can be written but never printed back.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			if err := client.SetConfigValue(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}

			_, err = fmt.Fprintf(s.env.Out, "%s = %s\n", strings.TrimSpace(args[0]),
				strings.TrimSpace(args[1]))

			return err
		},
	}
	// The value is whatever the user typed, even something that looks like a flag:
	// `dmm config set cache.max_size_gb -1` would otherwise be refused as an unknown shorthand.
	command.Flags().SetInterspersed(false)

	return command
}

func newConfigPathCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:     "path",
		Aliases: []string{"file"},
		Short:   "Print the settings file path",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			path, err := client.ConfigPath()
			if err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]string{"path": path})
			}

			_, err = fmt.Fprintln(s.env.Out, path)

			return err
		},
	}
}

func newConfigOpenCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "open",
		Short: "Open the settings folder in the file manager",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			path, err := client.ConfigPath()
			if err != nil {
				return err
			}

			dir := filepath.Dir(path)
			if err := platform.OpenDirectory(
				cmd.Context(),
				domain.CurrentPlatform(),
				dir,
			); err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]string{"directory": dir})
			}

			_, err = fmt.Fprintf(s.env.Out, "opened %s\n", dir)

			return err
		},
	}
}

func newConfigKeysCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "keys",
		Short: "List every addressable setting key",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			keys := api.ConfigKeys()
			if s.opts.asJSON {
				return writeJSON(s.env.Out, keys)
			}

			for _, key := range keys {
				if _, err := fmt.Fprintln(s.env.Out, key); err != nil {
					return err
				}
			}

			return nil
		},
	}
}

func newConfigPathsCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:     "paths",
		Aliases: []string{"default-paths"},
		Short:   "Print the default storage and cache folders",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dirs, err := platform.CurrentDirs()
			if err != nil {
				return err
			}

			paths := api.DefaultPaths{Storage: dirs.StorageRoot(), Cache: dirs.Cache}
			if s.opts.asJSON {
				return writeJSON(s.env.Out, paths)
			}

			fields := &Fields{}
			fields.Set("storage", paths.Storage)
			fields.Set("cache", paths.Cache)

			return fields.Render(s.env.Out)
		},
	}
}

func newConfigResetCommand(s *session) *cobra.Command {
	var (
		confirmed   bool
		modData     bool
		resetConfig bool
	)

	command := &cobra.Command{
		Use:   "reset",
		Short: "Delete all mods, the cache and every setting",
		Long: "Delete every managed mod, clear the download cache and restore the\n" +
			"default configuration. This action cannot be undone.\n\n" +
			"Pass --mod-data or --settings to delete only the chosen part: --mod-data\n" +
			"removes mods and the download cache while keeping settings, and\n" +
			"--settings resets the settings while keeping installed mods.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirmed {
				return fmt.Errorf("refusing to delete all data without --yes")
			}

			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			selective := cmd.Flags().Changed("mod-data") || cmd.Flags().Changed("settings")

			if selective {
				err = client.DeleteData(ctx, api.DeleteDataOptions{
					ModData: modData,
					Config:  resetConfig,
				})
			} else {
				err = client.DeleteAllData(ctx)
			}

			if err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]any{
					"deleted":  true,
					"mod_data": !selective || modData,
					"config":   !selective || resetConfig,
				})
			}

			if selective {
				if modData {
					_, err = fmt.Fprintln(s.env.Out, "mod data deleted")
					if err != nil {
						return err
					}
				}

				if resetConfig {
					_, err = fmt.Fprintln(s.env.Out, "configuration reset")
					return err
				}

				return nil
			}

			_, err = fmt.Fprintln(s.env.Out, "all data deleted")

			return err
		},
	}
	command.Flags().BoolVar(&confirmed, "yes", false, "confirm deleting data")
	command.Flags().BoolVar(
		&modData,
		"mod-data",
		false,
		"delete installed mods, cache and share records",
	)
	command.Flags().BoolVar(
		&resetConfig,
		"settings",
		false,
		"reset the configuration file to defaults",
	)

	return command
}

func newConfigEditCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "edit",
		Short: "Print the settings file to edit in place",
		Long: "Print where the settings file is and what the manager reads from it.\n\n" +
			"This command has to work over a pipe and in a test, and an editor\n" +
			"it launches is neither. The file is plain JSON and the manager\n" +
			"re-reads it on the next run.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			path, err := client.ConfigPath()
			if err != nil {
				return err
			}

			fmt.Fprintf(s.env.Out, "settings file: %s\n", path)

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]string{"path": path})
			}

			return nil
		},
	}
}
