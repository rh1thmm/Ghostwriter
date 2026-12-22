// Package cli wires the ghostwriter commands together.
//
// Each command follows the same shape: load the song and configuration, run the
// free checks, estimate the worst-case cost, and only then talk to the network.
// Spending money is the last step, never the first.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/drhythm/ghostwriter/internal/compose"
	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/song"
	"github.com/drhythm/ghostwriter/internal/ui"
)

// Version is overridden at build time with -ldflags.
var Version = "dev"

// ExitError carries a specific exit code without printing an error message.
// `lint --strict` and `lint` use it so that a non-zero status is not mistaken
// for a crash.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit %d", e.Code) }

// App is the state shared by every command.
type App struct {
	Dir        string
	ConfigPath string
	Cfg        config.Config
	Warnings   []string
	Out        io.Writer
	Err        io.Writer
	Prompt     *ui.Prompter
	Verbose    bool

	root   *cobra.Command
	llmCli *llm.Client
}

// Execute builds the command tree and runs it. The returned error is either a
// user-facing failure or an *ExitError.
func Execute() error {
	app := &App{Out: os.Stdout, Err: os.Stderr}
	root := app.newRoot()
	app.root = root
	return root.Execute()
}

func (a *App) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "ghostwriter",
		Short: "Zero-cost lyric drafting with a tiered model pipeline",
		Long: `ghostwriter keeps lyric drafting cheap.

A song directory holds song.json, plain-text sections/, one-line summaries.json,
and an append-only events.jsonl ledger. Drafting sends the target section plus
one-line summaries of the rest, so iteration does not replay the whole song.

Three model tiers share the work: a cheap router picks the tier, a workhorse
drafts and rerolls lines, and a premium model handles hooks, cadence, and final
polish. Hard token and cost caps are enforced before every request.`,
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Annotations["skipConfig"] == "true" {
				return nil
			}
			return a.loadConfig(cmd)
		},
	}
	root.Version = Version
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)

	root.PersistentFlags().StringVarP(&a.Dir, "dir", "d", ".", "song directory")
	root.PersistentFlags().StringVar(&a.ConfigPath, "config", "", "configuration file (default ~/.ghostwriterconf)")
	root.PersistentFlags().BoolVarP(&a.Verbose, "verbose", "v", false, "show per-request details on stderr")

	root.AddCommand(
		a.newInitCmd(),
		a.newDraftCmd(),
		a.newTweakCmd(),
		a.newLintCmd(),
		a.newExportCmd(),
		a.newViewCmd(),
		a.newStatusCmd(),
		a.newConfigCmd(),
		a.newModelCmd(),
		a.newVersionCmd(),
	)
	return root
}

// loadConfig resolves the configuration and applies flag overrides. Warnings are
// retained and printed by commands that talk to the network; they are not fatal
// because a stray comment line should not block a draft.
func (a *App) loadConfig(cmd *cobra.Command) error {
	path := a.ConfigPath
	if path == "" {
		p, err := config.Path()
		if err != nil {
			return err
		}
		path = p
	}
	a.ConfigPath = path

	cfg, warnings, err := config.LoadFile(path)
	if err != nil {
		return err
	}
	a.Cfg = cfg
	a.Warnings = warnings

	flags := cmd.Flags()
	if flags.Changed("base-url") {
		a.Cfg.BaseURL = strings.TrimRight(flagString(flags, "base-url"), "/")
	}
	if flags.Changed("api-key") {
		a.Cfg.APIKey = flagString(flags, "api-key")
	}
	for tier, flagName := range map[config.Tier]string{
		config.TierRouter:  "router-model",
		config.TierDraft:   "draft-model",
		config.TierPremium: "premium-model",
	} {
		if flags.Changed(flagName) {
			m := a.Cfg.Model(tier)
			m.ID = flagString(flags, flagName)
			a.Cfg.SetModel(tier, m)
		}
	}
	if flags.Changed("max-tokens") {
		a.Cfg.MaxTokensPerCall = flagInt(flags, "max-tokens")
	}
	if flags.Changed("max-cost-per-call") {
		a.Cfg.MaxCostPerCallUSD = flagFloat(flags, "max-cost-per-call")
	}
	if flags.Changed("max-cost-total") {
		a.Cfg.MaxCostTotalUSD = flagFloat(flags, "max-cost-total")
	}
	if flags.Changed("no-router") {
		a.Cfg.RouterEnabled = false
	}
	return nil
}

// addConfigFlags registers the shared overrides on a command that spends money.
func (a *App) addConfigFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.String("base-url", "", "override the API base URL")
	f.String("api-key", "", "override the API key")
	f.String("router-model", "", "override the router model")
	f.String("draft-model", "", "override the drafting model")
	f.String("premium-model", "", "override the premium model")
	f.Int("max-tokens", 0, "override the per-call output token cap")
	f.Float64("max-cost-per-call", 0, "override the per-call cost cap in USD")
	f.Float64("max-cost-total", 0, "override the total cost cap in USD")
	f.Bool("no-router", false, "skip the router model and use the free heuristic")
	for _, name := range []string{"base-url", "api-key", "router-model", "draft-model", "premium-model",
		"max-tokens", "max-cost-per-call", "max-cost-total", "no-router"} {
		_ = f.MarkHidden(name)
	}
}

// client returns the shared HTTP client, creating it on first use.
func (a *App) client() *llm.Client {
	if a.llmCli == nil {
		a.llmCli = llm.New(a.Cfg)
	}
	return a.llmCli
}

// prompt returns the shared prompter, creating it lazily so tests can swap Out.
func (a *App) prompt(nonInteractive bool) *ui.Prompter {
	if a.Prompt != nil {
		return a.Prompt
	}
	if nonInteractive {
		return ui.NewNonInteractive(a.Out)
	}
	p := ui.New()
	p.SetOut(a.Out)
	return p
}

// context returns a context cancelled by Ctrl-C so that an in-flight request is
// abandoned immediately instead of billing after the user has quit.
func (a *App) context() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// temperature returns the per-command override when one was supplied, else the
// configured value. A negative override means "not set".
func (a *App) temperature(override float64) float64 {
	if override >= 0 {
		return override
	}
	return a.Cfg.Temperature
}

// printWarnings emits configuration warnings once per command.
func (a *App) printWarnings() {
	if len(a.Warnings) == 0 {
		return
	}
	p := a.prompt(true)
	for _, w := range a.Warnings {
		p.Warn("config: %s", w)
	}
}

// song loads the song directory.
func (a *App) song() (*song.Song, error) {
	s, err := song.Load(a.Dir)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// requireConfig validates the configuration before a paid call. A dry run
// validates everything except the API key, because it sends nothing and should
// work on a machine that has not been given credentials yet.
func (a *App) requireConfig(dryRun bool) error {
	cfg := a.Cfg
	if dryRun && cfg.APIKey == "" {
		cfg.APIKey = "dry-run"
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("%w\nedit %s or run 'ghostwriter init'", err, a.ConfigPath)
	}
	return nil
}

// preflight enforces the per-call and total caps against the worst-case cost of
// a request. returned cost is the amount to record on success.
func (a *App) preflight(m config.Model, promptTokens, maxOut int) (float64, error) {
	cost := llm.WorstCaseCost(m, promptTokens, maxOut)
	if a.Cfg.MaxCostPerCallUSD > 0 && cost > a.Cfg.MaxCostPerCallUSD {
		return 0, fmt.Errorf("worst-case cost %s exceeds max_cost_per_call_usd %s (%d prompt + %d output tokens on %s)",
			llm.FormatUSD(cost), llm.FormatUSD(a.Cfg.MaxCostPerCallUSD), promptTokens, maxOut, m.ID)
	}
	events, err := song.ReadEvents(a.Dir)
	if err != nil {
		return 0, err
	}
	spent := song.Spend(events)
	if a.Cfg.MaxCostTotalUSD > 0 && spent+cost > a.Cfg.MaxCostTotalUSD {
		return 0, fmt.Errorf("spent %s of max_cost_total_usd %s; this request could add %s",
			llm.FormatUSD(spent), llm.FormatUSD(a.Cfg.MaxCostTotalUSD), llm.FormatUSD(cost))
	}
	return cost, nil
}

// recordSpend derives what to log from the provider's own usage when present,
// falling back to the pre-flight estimate. Ledger accuracy matters more than
// elegance here: the total cap is only as honest as these numbers.
func recordSpend(m config.Model, resp *llm.Response, promptTokens, maxOut int) (prompt, output int, cost float64) {
	prompt, output = resp.PromptTokens, resp.OutputTokens
	if prompt <= 0 {
		prompt = promptTokens
	}
	if output <= 0 {
		output = maxOut
	}
	cost = resp.CostUSD
	if cost <= 0 {
		cost = llm.Cost(m, prompt, output)
	}
	return prompt, output, cost
}

// printMessages renders a prompt for --dry-run.
func (a *App) printMessages(header string, msgs []llm.Message) {
	fmt.Fprintln(a.Out, header)
	fmt.Fprintln(a.Out, strings.Repeat("-", len(header)))
	fmt.Fprintln(a.Out, compose.RenderMessages(msgs))
	fmt.Fprintln(a.Out)
}

func flagString(f *pflag.FlagSet, name string) string {
	v, _ := f.GetString(name)
	return v
}

func flagInt(f *pflag.FlagSet, name string) int {
	v, _ := f.GetInt(name)
	return v
}

func flagFloat(f *pflag.FlagSet, name string) float64 {
	v, _ := f.GetFloat64(name)
	return v
}

// errNoSections is returned when a draft request matches nothing to write.
var errNoSections = errors.New("nothing to draft: every section already has lyrics (use --all or name a section)")
