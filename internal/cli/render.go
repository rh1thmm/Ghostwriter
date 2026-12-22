package cli

import (
	"fmt"
	"strings"

	"github.com/drhythm/ghostwriter/internal/lint"
	"github.com/drhythm/ghostwriter/internal/song"
	"github.com/drhythm/ghostwriter/internal/ui"
)

// printLyrics writes a section with absolute line numbers. Line numbers are the
// addressing scheme for `tweak`, so showing them by default teaches the syntax
// without a separate help screen.
func printLyrics(p *ui.Prompter, id string, lines []string, highlight []song.Range) {
	fmt.Fprintln(p.Out(), p.Style(ui.Bold, song.Label(id)))
	if song.Empty(lines) {
		p.Info("  (empty)")
		return
	}
	selected := map[int]bool{}
	for _, r := range highlight {
		for i := r.Start; i <= r.End; i++ {
			selected[i] = true
		}
	}
	for i, line := range lines {
		n := i + 1
		switch {
		case selected[n]:
			fmt.Fprintf(p.Out(), "  %s %2d | %s\n", p.Style(ui.Accent, ">"), n, line)
		case strings.TrimSpace(line) == "":
			fmt.Fprintln(p.Out())
		default:
			fmt.Fprintf(p.Out(), "    %2d | %s\n", n, line)
		}
	}
}

// printFindings renders a lint report grouped by severity, most serious first.
func printFindings(p *ui.Prompter, report lint.Report, onlySection string) {
	for _, sev := range []lint.Severity{lint.Error, lint.Warning, lint.Info} {
		for _, f := range report.Findings {
			if f.Severity != sev {
				continue
			}
			if onlySection != "" && f.Section != onlySection {
				continue
			}
			prefix := f.Section
			if prefix == "" {
				prefix = "song"
			}
			if f.Line > 0 {
				prefix = fmt.Sprintf("%s:%d", prefix, f.Line)
			}
			line := fmt.Sprintf("%-7s %s: %s", sev, prefix, f.Message)
			switch sev {
			case lint.Error:
				p.Error("%s", line)
			case lint.Warning:
				p.Warn("%s", line)
			default:
				p.Info("%s", line)
			}
		}
	}
}

// summarizeReport prints a one-line verdict.
func summarizeReport(p *ui.Prompter, report lint.Report) {
	if report.Clean() {
		p.Success("clean: no errors or warnings")
		return
	}
	p.Info("%d error(s), %d warning(s), %d note(s)",
		report.Count(lint.Error), report.Count(lint.Warning), report.Count(lint.Info))
}
