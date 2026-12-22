package cli

import (
	"fmt"
	"sort"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/config"
)

func (a *App) newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect and edit ~/.ghostwriterconf",
		Long: `The configuration file is a flat key=value list, safe to edit in any editor.
These subcommands read and patch it without reformatting comments or dropping
keys written by a newer version.`,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "path",
			Short: "Print the configuration file path",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, err := fmt.Fprintln(a.Out, a.ConfigPath)
				return err
			},
		},
		&cobra.Command{
			Use:   "show",
			Short: "Print the configuration with the API key masked",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				shown := a.Cfg
				if shown.APIKey != "" {
					shown.APIKey = maskKey(shown.APIKey)
				}
				_, err := fmt.Fprint(a.Out, shown.Render())
				return err
			},
		},
		&cobra.Command{
			Use:   "keys",
			Short: "List the keys the file format accepts",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				keys := config.KnownKeys()
				sort.Strings(keys)
				for _, k := range keys {
					fmt.Fprintln(a.Out, k)
				}
				return nil
			},
		},
		a.newConfigSetCmd(),
		&cobra.Command{
			Use:   "init",
			Short: "Create the configuration file with defaults if it is missing",
			Long: `Write the default configuration with mode 0600 when no file exists. An existing
file is only permission-repaired, never rewritten, so keys you have set are safe
to keep across installs and updates.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				created, err := config.EnsureFile(a.ConfigPath, config.Default())
				if err != nil {
					return err
				}
				p := a.prompt(!isTTY(cmd))
				if created {
					p.Success("created %s (chmod 600)", a.ConfigPath)
					p.Info("set your key with: ghostwriter config set api_key <key>")
					return nil
				}
				p.Info("kept existing %s (permissions repaired)", a.ConfigPath)
				return nil
			},
		},
	)
	return cmd
}

func (a *App) newConfigSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set one value, leaving everything else in the file alone",
		Example: `  ghostwriter config set draft_model deepseek/deepseek-v4.1-flash-1214
  ghostwriter config set max_cost_total_usd 1.50`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			key, value := args[0], args[1]
			if err := config.SetKey(a.ConfigPath, key, value); err != nil {
				return err
			}
			p := a.prompt(!isTTY(cmd))
			shown := value
			if key == "api_key" {
				shown = maskKey(value)
			}
			p.Success("%s=%s written to %s", key, shown, a.ConfigPath)
			return nil
		},
	}
}
