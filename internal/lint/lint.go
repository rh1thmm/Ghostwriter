// Package lint runs the deterministic, offline checks that stand between the
// user and a paid request.
//
// Everything here is local and cheap: structure drift, line budget overruns,
// duplicated lines, missing keywords, stale summaries, and a small cliché list.
// The point is not to judge the lyric but to catch the failures a model would
// happily be paid to reproduce.
package lint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/drhythm/ghostwriter/internal/song"
)

// Severity ranks a finding. Errors block, warnings advise, info explains.
type Severity int

// Severities in ascending order of seriousness.
const (
	Info Severity = iota
	Warning
	Error
)

// String renders the severity as it appears in CLI output.
func (s Severity) String() string {
	switch s {
	case Error:
		return "error"
	case Warning:
		return "warning"
	default:
		return "info"
	}
}

// Finding is one lint result anchored to a section (or to the song when Section
// is empty).
type Finding struct {
	Severity Severity
	Section  string
	Line     int
	Message  string
}

// Report is the full lint result.
type Report struct {
	Findings []Finding
}

// Add appends a finding.
func (r *Report) Add(sev Severity, section string, line int, format string, args ...any) {
	r.Findings = append(r.Findings, Finding{
		Severity: sev,
		Section:  section,
		Line:     line,
		Message:  fmt.Sprintf(format, args...),
	})
}

// Count returns the number of findings at a severity.
func (r Report) Count(sev Severity) int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

// Clean reports whether nothing worse than info was found.
func (r Report) Clean() bool { return r.Count(Error) == 0 && r.Count(Warning) == 0 }

// Failed reports whether the report should make the command exit non-zero.
// Strict mode treats warnings as failures.
func (r Report) Failed(strict bool) bool {
	if r.Count(Error) > 0 {
		return true
	}
	return strict && r.Count(Warning) > 0
}

// MaxLineRunes matches the prompt constraint so lint and generation agree on
// what a singable line is.
const MaxLineRunes = 80

// cliches are the phrases that make a draft sound generated. They are reported
// as warnings and are deliberately short; the model is asked to avoid them, and
// lint exists to verify that it did.
var cliches = []string{
	"neon", "shadows", "echoes", "symphony", "whisper", "embers",
	"kaleidoscope", "tapestry", "silhouette", "cascading", "reverberate",
	"in the end", "at the end of the day", "broken glass", "paper hearts",
}

// Check inspects the song, its lyrics, its summary cache, and any ledger events.
// all must contain an entry for every section in the structure.
func Check(s *song.Song, all map[string][]string, sums song.Summaries, events []song.Event) Report {
	var r Report
	checkMeta(s, &r)
	checkOrphans(s, &r)
	checkSections(s, all, &r)
	checkKeywords(s, all, &r)
	checkSummaries(s, all, sums, &r)
	checkLedger(events, &r)
	return r
}

func checkMeta(s *song.Song, r *Report) {
	if strings.TrimSpace(s.Title) == "" {
		r.Add(Warning, "", 0, "song has no title")
	}
	if strings.TrimSpace(s.Genre) == "" {
		r.Add(Warning, "", 0, "song has no genre; drafting has no stylistic anchor")
	}
	if strings.TrimSpace(s.Direction) == "" {
		r.Add(Warning, "", 0, "song has no direction; drafting has no narrative anchor")
	}
	if len(s.Sections) == 0 {
		r.Add(Error, "", 0, "song defines no sections")
	}
}

// checkOrphans flags section files that exist on disk but not in song.json.
// They are usually leftovers from an aborted init and silently never get
// exported, which looks like data loss to the user.
func checkOrphans(s *song.Song, r *Report) {
	dir := filepath.Join(s.Dir, song.SectionsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		r.Add(Error, "", 0, "cannot read %s: %v", song.SectionsDir, err)
		return
	}
	known := map[string]bool{}
	for _, sec := range s.Sections {
		known[filepath.Base(filepath.FromSlash(sec.File))] = true
	}
	for _, e := range entries {
		if e.IsDir() || known[e.Name()] {
			continue
		}
		r.Add(Warning, "", 0, "orphan file %s/%s is not referenced by song.json", song.SectionsDir, e.Name())
	}
}

func checkSections(s *song.Song, all map[string][]string, r *Report) {
	seenLines := map[string]string{}
	for _, sec := range s.Sections {
		lines := all[sec.ID]
		rawLines, readErr := rawSectionLines(s, sec)
		if readErr != nil {
			r.Add(Error, sec.ID, 0, "cannot read section file %s: %v", sec.File, readErr)
			continue
		}

		if song.Empty(lines) {
			r.Add(Info, sec.ID, 0, "not written yet; run 'ghostwriter draft %s'", sec.ID)
			continue
		}
		if limit := song.MaxLines(sec.Role); len(nonBlank(lines)) > limit {
			r.Add(Warning, sec.ID, 0, "%d lines exceeds the %d-line budget for a %s",
				len(nonBlank(lines)), limit, sec.Role)
		}

		withinSection := map[string]int{}
		for i, line := range lines {
			if i < len(rawLines) && rawLines[i] != strings.TrimRight(rawLines[i], " \t") {
				r.Add(Warning, sec.ID, i+1, "trailing whitespace")
			}
			if runes := []rune(line); len(runes) > MaxLineRunes {
				r.Add(Warning, sec.ID, i+1, "line is %d characters (limit %d)", len(runes), MaxLineRunes)
			}
			key := normalize(line)
			if key == "" {
				continue
			}
			if prev, dup := withinSection[key]; dup {
				r.Add(Warning, sec.ID, i+1, "duplicate of line %d in the same section", prev)
			} else {
				withinSection[key] = i + 1
			}
			if other, dup := seenLines[key]; dup && other != sec.ID {
				r.Add(Info, sec.ID, i+1, "line also appears in %s", other)
			} else if !dup {
				seenLines[key] = sec.ID
			}
			for _, cliche := range cliches {
				if strings.Contains(strings.ToLower(line), cliche) {
					r.Add(Warning, sec.ID, i+1, "stock phrase %q", cliche)
				}
			}
			for _, banned := range s.BannedWords {
				if banned == "" {
					continue
				}
				if strings.Contains(strings.ToLower(line), strings.ToLower(banned)) {
					r.Add(Warning, sec.ID, i+1, "banned word %q", banned)
				}
			}
		}
		checkRhyme(sec, lines, r)
	}
}

// rawSectionLines reads a section without normalisation so lint can see the
// whitespace that ReadSection deliberately trims.
func rawSectionLines(s *song.Song, sec song.Section) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(s.Dir, filepath.FromSlash(sec.File)))
	if err != nil {
		return nil, err
	}
	return song.SplitLines(string(data)), nil
}

var nonWord = regexp.MustCompile(`[^a-z0-9' ]+`)

// normalize lower-cases a line and collapses punctuation so that "Hold on." and
// "hold on" count as the same lyric.
func normalize(line string) string {
	s := strings.ToLower(strings.TrimSpace(line))
	s = nonWord.ReplaceAllString(s, "")
	return strings.Join(strings.Fields(s), " ")
}

// checkRhyme applies a deliberately loose end-rhyme heuristic. It only reports
// when a verse-like section has no rhyming pair at all, which is a strong
// enough signal to be useful without flagging intentional near-rhyme.
func checkRhyme(sec song.Section, lines []string, r *Report) {
	switch sec.Role {
	case song.RoleVerse, song.RolePreChorus, song.RoleBridge:
	default:
		return
	}
	ends := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(normalize(line))
		if len(fields) == 0 {
			continue
		}
		word := fields[len(fields)-1]
		if len([]rune(word)) < 2 {
			continue
		}
		ends = append(ends, string([]rune(word)[max(0, len([]rune(word))-2):]))
	}
	if len(ends) < 2 {
		return
	}
	counts := map[string]int{}
	for _, e := range ends {
		counts[e]++
	}
	for _, n := range counts {
		if n > 1 {
			return
		}
	}
	r.Add(Info, sec.ID, 0, "no end-rhyme detected in a %s; intentional if the cadence is conversational", sec.Role)
}

func checkKeywords(s *song.Song, all map[string][]string, r *Report) {
	if len(s.Keywords) == 0 {
		return
	}
	var full strings.Builder
	for _, lines := range all {
		full.WriteString(strings.ToLower(strings.Join(lines, " ")))
		full.WriteString("\n")
	}
	if strings.TrimSpace(full.String()) == "" {
		return
	}
	text := full.String()
	var missing []string
	for _, kw := range s.Keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" {
			continue
		}
		if !strings.Contains(text, strings.ToLower(kw)) {
			missing = append(missing, kw)
		}
	}
	sort.Strings(missing)
	for _, kw := range missing {
		r.Add(Warning, "", 0, "keyword %q does not appear in any section", kw)
	}
}

func checkSummaries(s *song.Song, all map[string][]string, sums song.Summaries, r *Report) {
	for _, sec := range s.Sections {
		lines := all[sec.ID]
		if song.Empty(lines) {
			continue
		}
		if sums.Stale(sec.ID, lines) {
			r.Add(Warning, sec.ID, 0, "summary is stale; the next draft sends the section's first line instead")
		}
		if sum := sums.Get(sec.ID); sum.Text == "" {
			r.Add(Info, sec.ID, 0, "no summary recorded")
		}
	}
}

func checkLedger(events []song.Event, r *Report) {
	if len(events) == 0 {
		r.Add(Info, "", 0, "no recorded requests yet")
		return
	}
	failures := 0
	for _, e := range events {
		if e.Status == song.StatusError {
			failures++
		}
	}
	if failures > 0 {
		r.Add(Info, "", 0, "%d of %d recorded requests failed; see %s", failures, len(events), song.EventsFile)
	}
}

func nonBlank(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}
