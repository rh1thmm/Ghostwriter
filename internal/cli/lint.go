package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/lint"
	"github.com/drhythm/ghostwriter/internal/song"
)

func (a *App) newLintCmd() *cobra.Command {
	var (
		strict bool
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "lint [section]",
		Short: "Run free local checks on the song",
		Long: `Check structure, line budgets, duplicates, keywords, summaries, and a short
cliché list. Nothing is sent to the network, so this is safe to run before
every paid command.

Exit status is 0 when only notes are found, 1 when errors exist. --strict also
fails on warnings.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := a.song()
			if err != nil {
				return err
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
			report := lint.Check(s, all, sums, events)

			filter := ""
			if len(args) == 1 {
				if _, ok := s.Section(args[0]); !ok {
					return fmt.Errorf("unknown section %q", args[0])
				}
				filter = args[0]
			}

			if asJSON {
				return a.printLintJSON(report, filter, strict)
			}
			p := a.prompt(!isTTY(cmd))
			p.Header(fmt.Sprintf("lint %s", a.Dir))
			if filter != "" {
				report = filterReport(report, filter)
			}
			printFindings(p, report, "")
			fmt.Fprintln(p.Out())
			summarizeReport(p, report)
			if report.Failed(strict) {
				return &ExitError{Code: 1}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&strict, "strict", false, "treat warnings as failures")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit machine-readable findings")
	return cmd
}

// readSections reads every section it can, leaving unreadable files absent so
// that lint reports them as errors instead of the command failing outright.
func (a *App) readSections(s *song.Song) map[string][]string {
	all := make(map[string][]string, len(s.Sections))
	for _, sec := range s.Sections {
		lines, err := s.ReadSection(sec.ID)
		if err != nil {
			continue
		}
		all[sec.ID] = lines
	}
	return all
}

func filterReport(report lint.Report, section string) lint.Report {
	out := lint.Report{}
	for _, f := range report.Findings {
		if f.Section == section || f.Section == "" {
			out.Findings = append(out.Findings, f)
		}
	}
	return out
}

func (a *App) printLintJSON(report lint.Report, section string, strict bool) error {
	if section != "" {
		report = filterReport(report, section)
	}
	type finding struct {
		Severity string `json:"severity"`
		Section  string `json:"section,omitempty"`
		Line     int    `json:"line,omitempty"`
		Message  string `json:"message"`
	}
	payload := struct {
		Findings []finding `json:"findings"`
		Errors   int       `json:"errors"`
		Warnings int       `json:"warnings"`
		Notes    int       `json:"notes"`
		Failed   bool      `json:"failed"`
	}{
		Findings: make([]finding, 0, len(report.Findings)),
		Errors:   report.Count(lint.Error),
		Warnings: report.Count(lint.Warning),
		Notes:    report.Count(lint.Info),
		Failed:   report.Failed(strict),
	}
	for _, f := range report.Findings {
		payload.Findings = append(payload.Findings, finding{
			Severity: f.Severity.String(), Section: f.Section, Line: f.Line, Message: f.Message,
		})
	}
	enc := json.NewEncoder(a.Out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return err
	}
	if payload.Failed {
		return &ExitError{Code: 1}
	}
	return nil
}
