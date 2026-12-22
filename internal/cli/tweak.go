package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/compose"
	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/lint"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/song"
)

func (a *App) newTweakCmd() *cobra.Command {
	var (
		lines       string
		instruction string
		tierName    string
		dryRun      bool
		skipLint    bool
		reroll      int
		temperature float64
	)
	cmd := &cobra.Command{
		Use:   "tweak <section> --lines <n|n-m> --instruction <text>",
		Short: "Rewrite specific lines of a section",
		Long: `Rewrite only the lines you select, leaving every other line untouched.

The model sees the selection with its absolute line numbers and one line of
surrounding context, so line numbers stay valid for the next tweak. The
replacement must have exactly as many lines as the selection; a reply that
changes the count is rejected rather than silently reshaping the song.

--reroll N sends up to N independent attempts and keeps the one with the fewest
local warnings. Each attempt is a paid call, so the default is 1.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tier, explicit, err := draftTier(tierName)
			if err != nil {
				return err
			}
			return a.runTweak(cmd, args[0], tweakOptions{
				lines: lines, instruction: instruction, dryRun: dryRun,
				skipLint: skipLint, reroll: reroll,
				tier: tier, tierExplicit: explicit, temperature: temperature,
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&lines, "lines", "", "line selection, e.g. 2, 2-3, or 1-2,5")
	f.StringVarP(&instruction, "instruction", "i", "", "what should change (required)")
	f.StringVar(&tierName, "tier", "auto", "model tier: auto, draft, or premium")
	f.BoolVar(&dryRun, "dry-run", false, "print the prompt and cost estimate without sending a request")
	f.BoolVar(&skipLint, "skip-lint", false, "skip the free local checks")
	f.IntVar(&reroll, "reroll", 1, "number of candidate replacements to generate and compare")
	f.Float64Var(&temperature, "temperature", -1, "sampling temperature for this pass (default: config)")
	a.addConfigFlags(cmd)
	return cmd
}

type tweakOptions struct {
	lines        string
	instruction  string
	dryRun       bool
	skipLint     bool
	reroll       int
	tier         config.Tier
	tierExplicit bool
	temperature  float64
}

func (a *App) runTweak(cmd *cobra.Command, id string, opt tweakOptions) error {
	if strings.TrimSpace(opt.instruction) == "" {
		return errors.New("tweak needs --instruction: say what should change")
	}
	if err := a.requireConfig(opt.dryRun); err != nil {
		return err
	}
	a.printWarnings()
	p := a.prompt(!isTTY(cmd))

	s, err := a.song()
	if err != nil {
		return err
	}
	sec, ok := s.Section(id)
	if !ok {
		return fmt.Errorf("unknown section %q (have %s)", id, strings.Join(ids(s), ", "))
	}
	before, err := s.ReadSection(id)
	if err != nil {
		return err
	}
	if song.Empty(before) {
		return fmt.Errorf("section %q is empty; draft it first with 'ghostwriter draft %s'", id, id)
	}
	ranges, err := song.ParseRanges(opt.lines)
	if err != nil {
		return err
	}
	if err := song.ValidateRanges(ranges, len(before)); err != nil {
		return fmt.Errorf("section %q has %d lines: %w", id, len(before), err)
	}

	all, err := s.ReadAll()
	if err != nil {
		return err
	}
	if !opt.skipLint {
		if err := a.guardLint(s, all); err != nil {
			return err
		}
	}
	sums, err := song.LoadSummaries(a.Dir)
	if err != nil {
		return err
	}

	ctx, cancel := a.context()
	defer cancel()

	cctx := compose.Context{
		Song: s, Section: sec, Lines: before,
		Summaries: sums, All: all, Instruction: opt.instruction,
	}
	tier := opt.tier
	reason := "requested"
	if !opt.tierExplicit {
		tier, reason = a.chooseTier(ctx, p, cctx, opt.instruction, opt.dryRun)
	}
	model := a.Cfg.Model(tier)
	msgs := compose.TweakMessages(cctx, ranges, opt.instruction)
	promptTokens := llm.PromptTokens(msgs)
	maxOut := outputBudget(a.Cfg.MaxTokensPerCall, sec.Role)
	estimate, err := a.preflight(model, promptTokens, maxOut)
	if err != nil {
		return err
	}

	header := fmt.Sprintf("tweak %s lines %s on %s (tier %s, %s)",
		id, strings.Join(rangeStrings(ranges), ","), model.ID, tier, reason)
	if opt.dryRun {
		a.printMessages(header, msgs)
		p.Info("prompt tokens ≈ %d, output cap %d, worst-case cost %s",
			promptTokens, maxOut, llm.FormatUSD(estimate))
		return nil
	}
	p.Info("%s", header)

	var (
		bestCandidate []string
		bestReplace   []string
		bestSummary   string
		bestScore     = -1
		attempts      int
		totalCost     float64
		totalIn       int
		totalOut      int
		lastErr       error
	)
	for i := 0; i < maxInt(1, opt.reroll); i++ {
		// Re-check the caps each attempt: a reroll loop is exactly where
		// "just one more" turns into overspend.
		if _, err := a.preflight(model, promptTokens, maxOut); err != nil {
			if bestCandidate == nil {
				return err
			}
			p.Warn("stopping rerolls: %v", err)
			break
		}
		resp, err := a.client().Chat(ctx, llm.Request{
			Model: model.ID, Messages: msgs, MaxTokens: maxOut,
			Temperature: a.temperature(opt.temperature), JSON: true, DisableReasoning: !model.Reasoning,
		})
		if err != nil {
			lastErr = err
			a.logFailure("tweak", id, model.ID, err)
			continue
		}
		res, err := compose.ParseSection(resp.Content)
		if err != nil {
			lastErr = err
			continue
		}
		attempts++
		pt, ot, cost := recordSpend(model, resp, promptTokens, maxOut)
		totalIn += pt
		totalOut += ot
		totalCost += cost

		candidate, err := song.ReplaceRanges(before, ranges, res.Lines)
		if err != nil {
			lastErr = fmt.Errorf("attempt %d: %w", i+1, err)
			a.logFailure("tweak", id, model.ID, lastErr)
			continue
		}
		score := a.scoreCandidate(s, all, sums, id, candidate)
		if opt.reroll > 1 {
			p.Info("  attempt %d: %d warning(s), %s", i+1, score, llm.FormatUSD(cost))
		}
		if bestScore < 0 || score < bestScore {
			bestCandidate, bestReplace, bestSummary, bestScore = candidate, res.Lines, res.Summary, score
		}
		if score == 0 && opt.reroll > 1 {
			break
		}
	}
	if bestCandidate == nil {
		if lastErr != nil {
			return fmt.Errorf("no usable replacement (%v); try --reroll 2 or select different lines", lastErr)
		}
		return errors.New("no usable replacement returned")
	}

	ev := song.Event{
		Command: "tweak", Section: id, Action: "tweak", Model: model.ID,
		PromptTokens: totalIn, OutputTokens: totalOut, CostUSD: totalCost,
		Status: song.StatusOK,
		Detail: fmt.Sprintf("lines=%s; tier=%s; attempts=%d; %s", strings.Join(rangeStrings(ranges), ","), tier, attempts, truncate(opt.instruction, 120)),
		Diff:   song.Diff(before, bestReplace, ranges),
	}
	if err := s.RecordSection(id, bestCandidate, bestSummary, ev); err != nil {
		return err
	}

	printLyrics(p, id, bestCandidate, ranges)
	p.Success("  %d/%d attempts, %d in / %d out tokens, %s (total %s)",
		attempts, maxInt(1, opt.reroll), totalIn, totalOut, llm.FormatUSD(totalCost), a.totalSpend())
	a.showSectionWarnings(p, id)
	return nil
}

// scoreCandidate counts local warnings and errors for the changed section
// without touching disk. Reroll uses it to prefer the cleaner of two drafts.
func (a *App) scoreCandidate(s *song.Song, all map[string][]string, sums song.Summaries, id string, candidate []string) int {
	scratch := make(map[string][]string, len(all))
	for k, v := range all {
		scratch[k] = v
	}
	scratch[id] = candidate
	// The summary will be rewritten when the candidate is committed, so score
	// against a matching hash rather than reporting the pending write as stale.
	scratchSums := song.Summaries{Sections: make(map[string]song.Summary, len(sums.Sections))}
	for k, v := range sums.Sections {
		scratchSums.Sections[k] = v
	}
	scratchSums.Set(id, sums.Get(id).Text, candidate)
	report := lint.Check(s, scratch, scratchSums, nil)
	score := 0
	for _, f := range report.Findings {
		if f.Section == id && f.Severity >= lint.Warning {
			score++
		}
	}
	return score
}

func rangeStrings(ranges []song.Range) []string {
	out := make([]string, len(ranges))
	for i, r := range ranges {
		out[i] = r.String()
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
