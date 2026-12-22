package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/lint"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/song"
	"github.com/drhythm/ghostwriter/internal/ui"
)

func (a *App) newStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the song, the model routing, and the spend ledger",
		Long: `Print a read-only summary: song metadata, section progress, recorded spend,
the configured endpoint and tiers, and the lint verdict.

Works without a song directory so that a fresh install can confirm its
configuration before the first init.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p := a.prompt(!isTTY(cmd))
			p.Header("configuration")
			p.Info("file:     %s", a.ConfigPath)
			p.Info("endpoint: %s", a.Cfg.BaseURL)
			p.Info("api key:  %s", maskKey(a.Cfg.APIKey))
			p.Info("routing:  %s", routingLabel(a.Cfg))
			p.Info("caps:     %s per call, %s total, %d output tokens",
				llm.FormatUSD(a.Cfg.MaxCostPerCallUSD), llm.FormatUSD(a.Cfg.MaxCostTotalUSD), a.Cfg.MaxTokensPerCall)
			for _, tier := range config.Tiers() {
				m := a.Cfg.Model(tier)
				p.Info("  %-7s %-40s %s in / %s out per 1M",
					tier, m.ID, llm.FormatUSD(m.InputPricePer1MUSD), llm.FormatUSD(m.OutputPricePer1MUSD))
			}

			s, err := song.Load(a.Dir)
			if err != nil {
				fmt.Fprintln(p.Out())
				p.Warn("no song in %s: %v", a.Dir, err)
				return nil
			}
			all := a.readSections(s)
			sums, err := song.LoadSummaries(a.Dir)
			if err != nil {
				return err
			}
			events, err := song.ReadEvents(a.Dir)
			if err != nil {
				return err
			}

			fmt.Fprintln(p.Out())
			p.Header("song")
			p.Info("directory: %s", s.Dir)
			p.Info("title:     %s", fallbackText(s.Title, "(untitled)"))
			p.Info("genre:     %s", fallbackText(s.Genre, "(unspecified)"))
			p.Info("direction: %s", fallbackText(s.Direction, "(unspecified)"))
			if len(s.Keywords) > 0 {
				p.Info("keywords:  %s", strings.Join(s.Keywords, ", "))
			}
			p.Info("revision:  %d", s.Revision)

			fmt.Fprintln(p.Out())
			p.Header("sections")
			for _, sec := range s.Sections {
				lines := all[sec.ID]
				state := "empty"
				if !song.Empty(lines) {
					state = fmt.Sprintf("%d lines", len(lines))
					if sums.Stale(sec.ID, lines) {
						state += ", summary stale"
					} else {
						state += ", summarized"
					}
				}
				label := song.Label(sec.ID)
				fmt.Fprintf(p.Out(), "  %-14s %-9s %s\n", sec.ID, sec.Role, p.Style(ui.Dim, label+" — "+state))
			}

			promptTokens, outputTokens := song.Usage(events)
			fmt.Fprintln(p.Out())
			p.Header("spend")
			p.Info("total:     %s across %d request(s)", llm.FormatUSD(song.Spend(events)), len(events))
			p.Info("tokens:    %d in / %d out", promptTokens, outputTokens)
			if name, cost, ok := lastSpend(events); ok {
				p.Info("last:      %s on %s", llm.FormatUSD(cost), name)
			}

			report := lint.Check(s, all, sums, events)
			fmt.Fprintln(p.Out())
			p.Header("lint")
			summarizeReport(p, report)
			return nil
		},
	}
	return cmd
}

func routingLabel(cfg config.Config) string {
	if !cfg.RouterEnabled {
		return "heuristic (router disabled)"
	}
	return "router model, heuristic fallback"
}

func lastSpend(events []song.Event) (string, float64, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Status == song.StatusOK {
			e := events[i]
			return fmt.Sprintf("%s/%s", e.Command, e.Section), e.CostUSD, true
		}
	}
	return "", 0, false
}

// maskKey keeps enough of the key to recognise it without exposing it to a
// screen share or a shell history file.
func maskKey(key string) string {
	if key == "" {
		return "(not set)"
	}
	if len(key) <= 8 {
		return "****"
	}
	return key[:4] + "…" + key[len(key)-4:]
}
