package commands

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/domain"
	appErrors "github.com/ChocolateNao/darktide-mod-manager/pkg/errors"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// newModHooksCommand assembles `dmm mod hooks`. Every subcommand is a
// read-modify-write over one mod's whole hook set, because UpdateModHooks
// replaces the set; a racing change loses one.
func newModHooksCommand(s *session) *cobra.Command {
	group := &cobra.Command{
		Use:   "hooks",
		Short: "Inspect and edit the hook scripts of a mod",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	group.AddCommand(
		newHooksListCommand(s),
		newHooksAddCommand(s),
		newHooksRemoveCommand(s),
		newHooksEditCommand(s),
		newHooksValidateCommand(s),
		newHooksRunCommand(s),
		newHooksTypesCommand(s),
		newHooksPhasesCommand(s),
	)

	return group
}

type hookScriptFlags struct {
	hookType  string
	content   string
	file      string
	workingTo string
	envVars   []string
	timeout   int
	disabled  bool
}

func (f *hookScriptFlags) bind(flags *pflag.FlagSet) {
	flags.StringVar(
		&f.hookType,
		"type",
		string(domain.LangLua),
		"script language: "+hookLanguageNames(),
	)
	flags.StringVar(&f.content, "content", "", "the script itself")
	flags.StringVar(&f.file, "file", "", "read the script from this file")
	flags.IntVar(
		&f.timeout,
		"timeout",
		0,
		"seconds this script may run for (0 uses the configured default)",
	)
	flags.StringVar(
		&f.workingTo,
		"workdir",
		"",
		"directory to run in, inside the mod or game folder",
	)
	flags.StringArrayVar(&f.envVars, "env", nil, "environment variable as NAME=VALUE (repeatable)")
}

func (f *hookScriptFlags) build() (domain.HookScript, error) {
	lang, err := parseHookLanguage(f.hookType)
	if err != nil {
		return domain.HookScript{}, err
	}

	body, err := hookContent(f.content, f.file)
	if err != nil {
		return domain.HookScript{}, err
	}

	for _, entry := range f.envVars {
		if err := validateEnvEntry(entry); err != nil {
			return domain.HookScript{}, err
		}
	}

	return domain.HookScript{
		Language:   lang,
		Content:    body,
		Timeout:    f.timeout,
		WorkingDir: strings.TrimSpace(f.workingTo),
		Env:        f.envVars,
		Disabled:   f.disabled,
	}, nil
}

type hookView struct {
	Phase      string   `json:"phase"`
	Type       string   `json:"type"`
	WorkingDir string   `json:"working_dir,omitempty"`
	Content    string   `json:"content,omitempty"`
	Env        []string `json:"env,omitempty"`
	Position   int      `json:"position"`
	Timeout    int      `json:"timeout,omitempty"`
	// EffectiveTimeout is what the executor would apply after the default, game
	// and permission caps, in seconds.
	EffectiveTimeout int  `json:"effective_timeout"`
	Disabled         bool `json:"disabled,omitempty"`
}

func newHooksListCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "list <mod>",
		Short: "List a mod's hook scripts",
		Long: "List a mod's hook scripts.\n\n" +
			"TIMEOUT is what the script declares (default = nothing declared);\n" +
			"EFFECTIVE is what the executor will apply once the configured\n" +
			"floor, ceiling, and permission caps are taken into account.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			ctx := cmd.Context()

			hooks, err := client.GetModHooks(ctx, args[0])
			if err != nil {
				return err
			}

			// Permission scopes hang off the mod, so the effective timeout is exact
			// only with it; a miss is tolerated.
			mod, err := client.GetMod(ctx, args[0])
			if err != nil {
				mod = nil
			}

			table := NewTable("PHASE", "#", "TYPE", "STATE", "TIMEOUT", "EFFECTIVE", "SCRIPT")

			views := make([]hookView, 0, hooks.Count())
			for _, phase := range domain.HookPhases() {
				for position, script := range hooks.For(phase) {
					effective := client.HookTimeout(ctx, script, mod)

					state := "active"
					if script.Disabled {
						state = "paused"
					}

					table.Add(string(phase), strconv.Itoa(position+1), string(script.Language),
						state,
						orDash(timeoutText(script.Timeout)),
						effectiveText(effective),
						Clip(script.Content))
					views = append(views, hookView{
						Phase:            string(phase),
						Position:         position + 1,
						Type:             string(script.Language),
						Timeout:          script.Timeout,
						EffectiveTimeout: int(effective.Seconds()),
						WorkingDir:       script.WorkingDir,
						Env:              script.Env,
						Content:          script.Content,
						Disabled:         script.Disabled,
					})
				}
			}

			return s.writeJSONOrTable(s.env.Out, views, table,
				"This mod has no hook scripts.")
		},
	}
}

func newHooksAddCommand(s *session) *cobra.Command {
	var (
		phase  string
		script hookScriptFlags
	)

	command := &cobra.Command{
		Use:   "add <mod>",
		Short: "Add a hook script",
		Long: "Add a hook script to one lifecycle phase of a mod.\n\n" +
			"--content is the script itself; --file reads the content from a file\n" +
			"instead, which is how a long Lua or JavaScript hook is written without\n" +
			"fighting the shell's quoting.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			parsedPhase, err := parseHookPhase(phase)
			if err != nil {
				return err
			}

			built, err := script.build()
			if err != nil {
				return err
			}

			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			modID := args[0]

			hooks, err := client.GetModHooks(cmd.Context(), modID)
			if err != nil {
				return err
			}

			existing := hooks.For(parsedPhase)
			existing = append(existing, built)
			hooks.Set(parsedPhase, existing)

			if err := client.UpdateModHooks(cmd.Context(), modID, hooks); err != nil {
				return err
			}

			_, err = fmt.Fprintf(s.env.Out, "added %s script to %s of %s\n",
				built.Language, parsedPhase, modID)

			return err
		},
	}
	flags := command.Flags()
	flags.StringVar(&phase, "phase", "", "lifecycle phase: "+phaseNames())
	script.bind(flags)
	flags.BoolVar(&script.disabled, "disabled", false, "save the script paused instead of active")

	return command
}

func newHooksRemoveCommand(s *session) *cobra.Command {
	var (
		phase string
		index int
		all   bool
	)

	command := &cobra.Command{
		Use:   "remove <mod>",
		Short: "Remove hook scripts",
		Long: "Remove a mod's hook scripts for one phase.\n\n" +
			"Without --index the whole phase is cleared; with it only that one\n" +
			"script goes. The position is 1-based, matching what `hooks list`\n" +
			"prints, and counts only the scripts in that phase.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			parsedPhase, err := parseHookPhase(phase)
			if err != nil {
				return err
			}
			// Positions are 1-based, and 0 is the zero value whether or not
			// --index was typed.
			givenIndex := cmd.Flags().Changed("index")
			if givenIndex && index <= 0 {
				return fatalf("--index is 1-based, got %d; 0 names no script", index)
			}

			if givenIndex && all {
				return fatalf("--index and --all cannot be combined")
			}

			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			modID := args[0]

			hooks, err := client.GetModHooks(cmd.Context(), modID)
			if err != nil {
				return err
			}

			existing := hooks.For(parsedPhase)
			switch {
			case all || !givenIndex:
				removed := len(existing)

				hooks.Set(parsedPhase, nil)

				if err := client.UpdateModHooks(cmd.Context(), modID, hooks); err != nil {
					return err
				}

				_, err = fmt.Fprintf(s.env.Out, "removed %s from %s of %s\n",
					plural(removed, "script", "scripts"), parsedPhase, modID)

				return err
			case index > len(existing):
				return fatalf("%s of %s has %s; there is no script %d",
					parsedPhase, modID, plural(len(existing), "script", "scripts"), index)
			default:
				// Removing from the middle keeps the other scripts' order: two
				// hooks in one phase run in listing order, and a setup that ran last breaks.
				kept := make([]domain.HookScript, 0, len(existing)-1)
				kept = append(kept, existing[:index-1]...)
				kept = append(kept, existing[index:]...)
				hooks.Set(parsedPhase, kept)

				if err := client.UpdateModHooks(cmd.Context(), modID, hooks); err != nil {
					return err
				}

				_, err = fmt.Fprintf(s.env.Out, "removed script %d of %s from %s\n",
					index, parsedPhase, modID)

				return err
			}
		},
	}
	flags := command.Flags()
	flags.StringVar(&phase, "phase", "", "lifecycle phase: "+phaseNames())
	flags.IntVar(&index, "index", 0, "remove only this 1-based position in the phase")
	flags.BoolVar(&all, "all", false, "remove every script in the phase (the default)")

	return command
}

func newHooksValidateCommand(s *session) *cobra.Command {
	var script hookScriptFlags

	command := &cobra.Command{
		Use:   "validate <mod>",
		Short: "Check a hook script without storing or running it",
		Long: "Validate a script against a mod the way saving a hook does, without\n" +
			"changing the mod's hooks. --content or --file supplies the script; the\n" +
			"language, timeout, working directory and environment flags match\n" +
			"`dmm mod hooks add`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			built, err := script.build()
			if err != nil {
				return err
			}

			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			mod, err := client.GetMod(cmd.Context(), args[0])
			if err != nil {
				return err
			}

			if err := client.ValidateHookScript(cmd.Context(), built, mod); err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]any{
					"mod_id": args[0],
					"valid":  true,
				})
			}

			_, err = fmt.Fprintf(s.env.Out, "hook script is valid for %s\n", args[0])

			return err
		},
	}
	script.bind(command.Flags())

	return command
}

func newHooksRunCommand(s *session) *cobra.Command {
	var script hookScriptFlags

	command := &cobra.Command{
		Use:   "run <mod>",
		Short: "Run a hook script against a mod without saving it",
		Long: "Execute a hook script by hand under the same containment rules a\n" +
			"normal hook run uses. The script is not added to the mod's hooks.\n" +
			"--content or --file supplies it; the remaining flags match\n" +
			"`dmm mod hooks add`.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			built, err := script.build()
			if err != nil {
				return err
			}

			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			mod, err := client.GetMod(cmd.Context(), args[0])
			if err != nil {
				return err
			}

			if err := client.RunHookScripts(
				cmd.Context(),
				[]api.HookScript{built},
				mod,
			); err != nil {
				return err
			}

			if s.opts.asJSON {
				return writeJSON(s.env.Out, map[string]any{
					"mod_id":   args[0],
					"language": string(built.Language),
					"ran":      true,
				})
			}

			_, err = fmt.Fprintf(s.env.Out, "ran %s script against %s\n", built.Language, args[0])

			return err
		},
	}
	script.bind(command.Flags())

	return command
}

func newHooksTypesCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "types",
		Short: "List hook script languages and whether this build can run them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			types := api.HookTypes()
			views := make([]hookTypeView, 0, len(types))
			table := NewTable("TYPE", "RUNNABLE")

			for _, name := range types {
				supported := client.SupportsHookType(cmd.Context(), name)
				views = append(views, hookTypeView{Type: name, Supported: supported})
				table.Add(name, yesNo(supported))
			}

			return s.writeJSONOrTable(
				s.env.Out,
				views,
				table,
				"No hook script languages are registered.",
			)
		},
	}
}

type hookTypeView struct {
	Type      string `json:"type"`
	Supported bool   `json:"supported"`
}

func newHooksPhasesCommand(s *session) *cobra.Command {
	return &cobra.Command{
		Use:   "phases",
		Short: "List the lifecycle phases a hook can attach to",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			phases := api.HookPhases()
			if s.opts.asJSON {
				return writeJSON(s.env.Out, phases)
			}

			table := NewTable("PHASE")
			for _, phase := range phases {
				table.Add(phase)
			}

			return table.Render(s.env.Out)
		},
	}
}

func newHooksEditCommand(s *session) *cobra.Command {
	var from string

	command := &cobra.Command{
		Use:   "edit <mod>",
		Short: "Print a mod's hooks, or replace them from a file",
		Long: "Print a mod's hook set as JSON, or replace it with the JSON read\n" +
			"from --from.\n\n" +
			"This command has to work over a pipe and in a test, and an editor\n" +
			"it launches is neither. Print, edit the file, and feed it back with\n" +
			"--from instead; the printed shape is exactly what --from reads.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := s.client(cmd.Context())
			if err != nil {
				return err
			}

			modID := args[0]

			hooks, err := client.GetModHooks(cmd.Context(), modID)
			if err != nil {
				return err
			}

			if strings.TrimSpace(from) == "" {
				return writeJSON(s.env.Out, hooks)
			}

			replacement, err := readHooksFile(from)
			if err != nil {
				return err
			}

			if err := client.UpdateModHooks(cmd.Context(), modID, replacement); err != nil {
				return err
			}

			_, err = fmt.Fprintf(s.env.Out, "replaced the hooks of %s with %s (%d scripts)\n",
				modID, from, replacement.Count())

			return err
		},
	}
	command.Flags().StringVar(
		&from,
		"from",
		"",
		"read the replacement hook set from this JSON file",
	)

	return command
}

// readHooksFile reads a hook set from JSON on disk. Every failure names the file:
// a bare JSON error with no path sends the user hunting through shell history.
func readHooksFile(path string) (api.ModHooks, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return api.ModHooks{}, appErrors.Wrap(err, appErrors.ErrCodeNotFound,
			"cannot read hooks from %s", path)
	}

	if len(strings.TrimSpace(string(data))) == 0 {
		return api.ModHooks{}, fatalf("%s is empty; it must hold a JSON hook set", path)
	}

	var hooks api.ModHooks
	if err := json.Unmarshal(data, &hooks); err != nil {
		return api.ModHooks{}, appErrors.Wrap(
			err,
			appErrors.ErrCodeInvalidArgument,
			"cannot parse hooks from %s: it must be a JSON object of phase names to script lists",
			path,
		)
	}

	return hooks, nil
}

// hookContent returns the script body from --content or --file, exactly one of
// which must be given. A blank body still runs and still times out, so it is
// refused here.
func hookContent(content, file string) (string, error) {
	content = strings.TrimSpace(content)

	file = strings.TrimSpace(file)
	switch {
	case content == "" && file == "":
		return "", fatalf("give the script with --content or --file")
	case content != "" && file != "":
		return "", fatalf("--content and --file cannot be combined")
	case file != "":
		data, err := os.ReadFile(file)
		if err != nil {
			return "", appErrors.Wrap(err, appErrors.ErrCodeNotFound, "cannot read script %s", file)
		}

		return string(data), nil
	default:
		return content, nil
	}
}

// validateEnvEntry checks a NAME=VALUE pair before it reaches the manager, which
// refuses it too but only after fetching the mod and printing nothing useful.
func validateEnvEntry(entry string) error {
	name, _, found := strings.Cut(entry, "=")
	if !found {
		return fatalf("--env %q is not NAME=VALUE", entry)
	}

	if strings.TrimSpace(name) == "" {
		return fatalf("--env %q has an empty name", entry)
	}

	return nil
}

func parseHookPhase(text string) (domain.HookPhase, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", fatalf("--phase is required; use one of %s", phaseNames())
	}

	phase, ok := domain.ParseHookPhase(trimmed)
	if !ok {
		return "", fatalf("unknown phase %q; use one of %s", trimmed, phaseNames())
	}

	return phase, nil
}

// parseHookLanguage turns a --type argument into a script language. The
// comparison is case-insensitive because a shell user types `LUA` and means lua;
// the stored value is the lower-case one the executor's registry is keyed by.
func parseHookLanguage(text string) (domain.ScriptLanguage, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", fatalf("--type is required; use one of %s", hookLanguageNames())
	}

	lang, err := domain.ParseScriptLanguage(trimmed)
	if err != nil {
		return "", fatalf(
			"unknown script language %q; use one of %s",
			trimmed,
			hookLanguageNames(),
		)
	}

	return lang, nil
}

func phaseNames() string {
	phases := make([]string, 0, len(domain.HookPhases()))
	for _, phase := range domain.HookPhases() {
		phases = append(phases, string(phase))
	}

	return strings.Join(phases, ", ")
}

func hookLanguageNames() string {
	langs := make([]string, 0, len(domain.ScriptLanguages()))
	for _, lang := range domain.ScriptLanguages() {
		langs = append(langs, string(lang))
	}

	return strings.Join(langs, ", ")
}

// timeoutText renders a script's timeout, where zero means "use the configured
// default" and printing 0s would read as "no time at all".
func timeoutText(seconds int) string {
	if seconds <= 0 {
		return "default"
	}

	return strconv.Itoa(seconds) + "s"
}

// effectiveText renders the timeout the executor will apply. Zero means none is
// wired or the duration rounded away, so a dash is printed.
func effectiveText(d time.Duration) string {
	switch {
	case d <= 0:
		return "-"
	case d < time.Second:
		return "<1s"
	case d%time.Second == 0:
		return strconv.Itoa(int(d.Seconds())) + "s"
	default:
		return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s"
	}
}
