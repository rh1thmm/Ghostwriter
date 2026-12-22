package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/compose"
	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/lint"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/song"
	"github.com/drhythm/ghostwriter/internal/ui"
)

func (a *App) newDraftCmd() *cobra.Command {
	var (
		all         bool
		force       bool
		dryRun      bool
		skipLint    bool
		tierName    string
		instruction string
		reuse       bool
		fresh       bool
		temperature float64
	)
	cmd := &cobra.Command{
		Use:   "draft [section...]",
		Short: "Draft empty sections, or redraft the ones you name",
		Long: `Draft lyrics with the tiered pipeline.

With no arguments, every empty section is written in structure order. Naming a
section drafts just that one; naming a written section redrafts it and shows the
current text to the model. --all drafts everything, including written sections.

The target section is sent in full. Every other section is sent as its one-line
summary plus the last line of the preceding section, which keeps the fifth
revision as cheap as the first. --dry-run prints the exact prompt and the
worst-case cost without sending anything.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			tier, explicit, err := draftTier(tierName)
			if err != nil {
				return err
			}
			return a.runDraft(cmd, args, draftOptions{
				all: all, force: force, dryRun: dryRun, skipLint: skipLint,
				tier: tier, tierExplicit: explicit, instruction: instruction,
				reuse: reuse, fresh: fresh, temperature: temperature,
			})
		},
	}
	f := cmd.Flags()
	f.BoolVar(&all, "all", false, "draft every section, including ones that already have lyrics")
	f.BoolVar(&force, "force", false, "regenerate sections even if they already have lyrics")
	f.BoolVar(&dryRun, "dry-run", false, "print the prompt and cost estimate without sending a request")
	f.BoolVar(&skipLint, "skip-lint", false, "skip the free local checks")
	f.StringVar(&tierName, "tier", "auto", "model tier: auto, draft, or premium")
	f.StringVarP(&instruction, "instruction", "i", "", "extra guidance for this pass")
	f.BoolVar(&reuse, "reuse", true, "copy an earlier section with the same role instead of drafting it again")
	f.BoolVar(&fresh, "fresh", false, "ignore the previous version and write new lines from the brief alone")
	f.Float64Var(&temperature, "temperature", -1, "sampling temperature for this pass (default: config)")
	a.addConfigFlags(cmd)
	return cmd
}

type draftOptions struct {
	all          bool
	force        bool
	dryRun       bool
	skipLint     bool
	tier         config.Tier
	tierExplicit bool
	instruction  string
	reuse        bool
	fresh        bool
	temperature  float64
}

// draftTier rejects the router tier: routing is a decision, not a writing
// model, so asking to draft with it is always a mistake worth naming.
func draftTier(name string) (tier config.Tier, explicit bool, err error) {
	tier, err = config.ParseTier(name)
	if err != nil {
		return "", false, err
	}
	if tier == config.TierRouter {
		return "", false, errors.New("the router tier only chooses tiers; use auto, draft, or premium")
	}
	return tier, tier != config.TierAuto, nil
}

func (a *App) runDraft(cmd *cobra.Command, args []string, opt draftOptions) error {
	if err := a.requireConfig(opt.dryRun); err != nil {
		return err
	}
	a.printWarnings()
	p := a.prompt(!isTTY(cmd))

	s, err := a.song()
	if err != nil {
		return err
	}
	allLines, err := s.ReadAll()
	if err != nil {
		return err
	}

	batch := len(args) == 0
	targets, err := selectDraftTargets(s, allLines, args, opt)
	if err != nil {
		return err
	}
	if !opt.skipLint {
		if err := a.guardLint(s, allLines); err != nil {
			return err
		}
	}

	ctx, cancel := a.context()
	defer cancel()

	for _, id := range targets {
		if err := a.draftSection(ctx, p, id, opt, batch); err != nil {
			return err
		}
	}
	return nil
}

// selectDraftTargets expands the arguments into a concrete list and validates
// every id before the first paid call, so a typo halfway through a batch does
// not waste the sections that already succeeded.
func selectDraftTargets(s *song.Song, all map[string][]string, args []string, opt draftOptions) ([]string, error) {
	var targets []string
	switch {
	case len(args) > 0:
		for _, id := range args {
			if _, ok := s.Section(id); !ok {
				return nil, fmt.Errorf("unknown section %q (have %s)", id, strings.Join(ids(s), ", "))
			}
			targets = append(targets, id)
		}
	case opt.all:
		targets = ids(s)
	default:
		for _, sec := range s.Sections {
			if opt.force || song.Empty(all[sec.ID]) {
				targets = append(targets, sec.ID)
			}
		}
	}
	if len(targets) == 0 {
		return nil, errNoSections
	}
	return targets, nil
}

// guardLint aborts a batch when the song itself is broken. Warnings are printed
// but do not block: an unwritten chorus is not a reason to refuse a verse.
func (a *App) guardLint(s *song.Song, all map[string][]string) error {
	sums, err := song.LoadSummaries(a.Dir)
	if err != nil {
		return err
	}
	events, err := song.ReadEvents(a.Dir)
	if err != nil {
		return err
	}
	report := lint.Check(s, all, sums, events)
	p := a.prompt(true)
	if report.Count(lint.Error) > 0 {
		printFindings(p, report, "")
		return errors.New("lint found errors; run 'ghostwriter lint' for details, or pass --skip-lint")
	}
	for _, f := range report.Findings {
		if f.Severity == lint.Warning {
			p.Warn("%s: %s", sectionOrSong(f.Section), f.Message)
		}
	}
	return nil
}

func (a *App) draftSection(ctx context.Context, p *ui.Prompter, id string, opt draftOptions, batch bool) error {
	// Reload each iteration: the previous section's summary is now on disk and
	// is exactly what the next prompt should compress.
	s, err := a.song()
	if err != nil {
		return err
	}
	allLines, err := s.ReadAll()
	if err != nil {
		return err
	}
	sums, err := song.LoadSummaries(a.Dir)
	if err != nil {
		return err
	}
	sec, ok := s.Section(id)
	if !ok {
		return fmt.Errorf("unknown section %q", id)
	}
	// A repeated chorus is usually the same words. Copy it for free instead of
	// paying a premium model to rediscover it. Only batch runs reuse, so naming
	// a section explicitly always means "write this one".
	if opt.reuse && batch && reuseEligible(sec.Role) && song.Empty(allLines[id]) {
		if src := earlierSameRole(s, allLines, sec); src != "" {
			summary := sums.Get(src).Text
			if sums.Stale(src, allLines[src]) || summary == "" {
				summary = truncate(strings.TrimSpace(allLines[src][0]), 90)
			}
			ev := song.Event{
				Command: "draft", Section: id, Action: "reuse", Model: "none",
				Status: song.StatusOK, Detail: "copied " + src,
			}
			if err := s.RecordSection(id, allLines[src], summary, ev); err != nil {
				return err
			}
			printLyrics(p, id, allLines[src], nil)
			p.Success("  reused %s: no request, $0", src)
			return nil
		}
	}

	cctx := compose.Context{
		Song: s, Section: sec, Lines: allLines[id],
		Summaries: sums, All: allLines, Instruction: opt.instruction,
	}

	tier := opt.tier
	reason := "requested"
	if !opt.tierExplicit {
		tier, reason = a.chooseTier(ctx, p, cctx, opt.instruction, opt.dryRun)
	}

	msgs := compose.DraftMessages(cctx, opt.instruction, opt.fresh)
	model := a.Cfg.Model(tier)
	promptTokens := llm.PromptTokens(msgs)
	maxOut := outputBudget(a.Cfg.MaxTokensPerCall, sec.Role)
	estimate, err := a.preflight(model, promptTokens, maxOut)
	if err != nil {
		return err
	}

	header := fmt.Sprintf("%s: %s on %s (tier %s, %s)", s.Label(id), actionFor(cctx.Lines), model.ID, tier, reason)
	if opt.dryRun {
		a.printMessages(header, msgs)
		p.Info("prompt tokens ≈ %d, output cap %d, worst-case cost %s",
			promptTokens, maxOut, llm.FormatUSD(estimate))
		return nil
	}

	p.Info("%s", header)
	resp, err := a.client().Chat(ctx, llm.Request{
		Model:            model.ID,
		Messages:         msgs,
		MaxTokens:        maxOut,
		Temperature:      a.temperature(opt.temperature),
		JSON:             true,
		DisableReasoning: !model.Reasoning,
	})
	if err != nil {
		a.logFailure("draft", id, model.ID, err)
		return err
	}
	res, err := compose.ParseSection(resp.Content)
	if err != nil {
		a.logFailure("draft", id, model.ID, err)
		return err
	}

	promptTokens, outputTokens, cost := recordSpend(model, resp, promptTokens, maxOut)
	action := actionFor(cctx.Lines)
	ev := song.Event{
		Command: "draft", Section: id, Action: action, Model: model.ID,
		PromptTokens: promptTokens, OutputTokens: outputTokens, CostUSD: cost,
		Status: song.StatusOK, Detail: fmt.Sprintf("tier=%s; %s", tier, reason),
	}
	if err := s.RecordSection(id, res.Lines, res.Summary, ev); err != nil {
		return err
	}

	printLyrics(p, id, res.Lines, nil)
	p.Success("  %d lines, %d in / %d out tokens, %s (total %s)",
		len(res.Lines), promptTokens, outputTokens, llm.FormatUSD(cost), a.totalSpend())
	if action == "redraft" {
		if ratio := overlapRatio(cctx.Lines, res.Lines); ratio >= 0.5 {
			p.Warn("  %.0f%% of lines are unchanged from the previous version; try --fresh or give a different instruction",
				ratio*100)
		}
	}
	a.showSectionWarnings(p, id)
	return nil
}

// chooseTier asks the router model which tier fits, falling back to the free
// heuristic whenever routing is disabled, unaffordable, or broken. A routing
// failure must never prevent the draft itself.
func (a *App) chooseTier(ctx context.Context, p *ui.Prompter, cctx compose.Context, intent string, dryRun bool) (config.Tier, string) {
	fallback := func(why string) (config.Tier, string) {
		return compose.HeuristicTier(cctx.Section.Role, intent), why
	}
	if !a.Cfg.RouterEnabled {
		return fallback("router disabled")
	}
	if dryRun {
		return fallback("heuristic during --dry-run")
	}
	model := a.Cfg.Model(config.TierRouter)
	msgs := compose.RouterMessages(cctx, intent)
	promptTokens := llm.PromptTokens(msgs)
	const routerBudget = 100
	if _, err := a.preflight(model, promptTokens, routerBudget); err != nil {
		p.Warn("router skipped: %v", err)
		return fallback("heuristic after budget check")
	}
	resp, err := a.client().Chat(ctx, llm.Request{
		Model: model.ID, Messages: msgs, MaxTokens: routerBudget,
		Temperature: 0, JSON: true,
	})
	if err != nil {
		a.logFailure("route", cctx.Section.ID, model.ID, err)
		p.Warn("router failed (%v); using heuristic", err)
		return fallback("heuristic after router error")
	}
	tier, why := compose.ParseRouter(resp.Content)
	pt, ot, cost := recordSpend(model, resp, promptTokens, routerBudget)
	if err := song.AppendEvent(a.Dir, song.Event{
		Command: "route", Section: cctx.Section.ID, Action: string(tier), Model: model.ID,
		PromptTokens: pt, OutputTokens: ot, CostUSD: cost, Status: song.StatusOK,
		Detail: why,
	}); err != nil {
		return tier, why
	}
	if a.Verbose {
		p.Info("router: %s (%s) for %s", tier, why, llm.FormatUSD(cost))
	}
	return tier, why
}

// logFailure appends a zero-cost error event so that repeated provider failures
// are visible in the ledger without being mistaken for spend.
func (a *App) logFailure(command, section, model string, cause error) {
	_ = song.AppendEvent(a.Dir, song.Event{
		Command: command, Section: section, Model: model,
		Status: song.StatusError, Detail: truncate(cause.Error(), 300),
	})
}

func (a *App) totalSpend() string {
	events, err := song.ReadEvents(a.Dir)
	if err != nil {
		return "?"
	}
	return llm.FormatUSD(song.Spend(events))
}

// showSectionWarnings re-runs lint after a write and prints only findings that
// belong to the section just changed. This is free and catches over-long lines
// while the user still remembers what they asked for.
func (a *App) showSectionWarnings(p *ui.Prompter, id string) {
	s, err := a.song()
	if err != nil {
		return
	}
	all, err := s.ReadAll()
	if err != nil {
		return
	}
	sums, err := song.LoadSummaries(a.Dir)
	if err != nil {
		return
	}
	events, err := song.ReadEvents(a.Dir)
	if err != nil {
		return
	}
	report := lint.Check(s, all, sums, events)
	printFindings(p, report, id)
}

// reuseEligible reports whether a role is a refrain whose repeats are normally
// the same words. Verse and bridge repeats are new writing and must be paid for.
func reuseEligible(role string) bool {
	return role == song.RoleChorus || role == song.RoleHook
}

// earlierSameRole finds a written section before sec with the same role, which
// is the candidate a repeated chorus should copy from.
func earlierSameRole(s *song.Song, all map[string][]string, sec song.Section) string {
	limit := s.Index(sec.ID)
	for i := 0; i < limit; i++ {
		prev := s.Sections[i]
		if prev.Role == sec.Role && !song.Empty(all[prev.ID]) {
			return prev.ID
		}
	}
	return ""
}

// overlapRatio measures how much of a redraft duplicates the previous version.
// Exact line matches are enough here: paraphrases are the model's problem, but
// copy-paste is something the user can act on immediately.
func overlapRatio(before, after []string) float64 {
	seen := map[string]bool{}
	for _, line := range before {
		if key := strings.ToLower(strings.TrimSpace(line)); key != "" {
			seen[key] = true
		}
	}
	if len(seen) == 0 {
		return 0
	}
	hits := 0
	for _, line := range after {
		if seen[strings.ToLower(strings.TrimSpace(line))] {
			hits++
		}
	}
	return float64(hits) / float64(len(seen))
}

func actionFor(lines []string) string {
	if song.Empty(lines) {
		return "create"
	}
	return "redraft"
}

// outputBudget keeps small sections from paying for tokens they cannot use.
// The allowance covers the role's maximum line count, the JSON envelope, and the
// summary, then defers to the configured cap when that is smaller.
func outputBudget(configured int, role string) int {
	suggested := song.MaxLines(role)*20 + 80
	if configured > 0 && suggested > configured {
		return configured
	}
	return suggested
}

func ids(s *song.Song) []string {
	out := make([]string, len(s.Sections))
	for i, sec := range s.Sections {
		out[i] = sec.ID
	}
	return out
}

func sectionOrSong(id string) string {
	if id == "" {
		return "song"
	}
	return id
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
