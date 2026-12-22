package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drhythm/ghostwriter/internal/song"
)

// fixture builds a two-section song on disk and returns the song, its lyrics,
// and the summary cache.
func fixture(t *testing.T, verse []string, chorus []string) (*song.Song, map[string][]string, song.Summaries) {
	t.Helper()
	s, err := song.New("Title", "folk", "leaving", []string{"river"}, []string{song.RoleVerse, song.RoleChorus})
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = t.TempDir()
	if err := song.Scaffold(s, false); err != nil {
		t.Fatal(err)
	}
	if verse != nil {
		if err := s.WriteSection("verse1", verse); err != nil {
			t.Fatal(err)
		}
	}
	if chorus != nil {
		if err := s.WriteSection("chorus1", chorus); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	sums := song.Summaries{Sections: map[string]song.Summary{}}
	for id, lines := range all {
		if len(lines) > 0 {
			sums.Set(id, "summary of "+id, lines)
		}
	}
	if err := song.SaveSummaries(s.Dir, sums); err != nil {
		t.Fatal(err)
	}
	return s, all, sums
}

func TestCleanSongHasNoProblems(t *testing.T) {
	s, all, sums := fixture(t, []string{"The river takes the long way out"}, []string{"Hold on, hold on"})
	report := Check(s, all, sums, nil)
	if report.Count(Error)+report.Count(Warning) != 0 {
		t.Fatalf("unexpected findings: %+v", report.Findings)
	}
}

func TestMissingKeywordAndStaleSummary(t *testing.T) {
	s, all, sums := fixture(t, []string{"Nothing relevant here"}, []string{"Hold on, hold on"})
	sums.Sections["verse1"] = song.Summary{Text: "old", Hash: "sha256:deadbeef"}
	report := Check(s, all, sums, nil)

	var keywords, stale bool
	for _, f := range report.Findings {
		if strings.Contains(f.Message, `keyword "river"`) && f.Severity == Warning {
			keywords = true
		}
		if f.Section == "verse1" && strings.Contains(f.Message, "stale") {
			stale = true
		}
	}
	if !keywords {
		t.Fatalf("missing keyword not reported: %+v", report.Findings)
	}
	if !stale {
		t.Fatalf("stale summary not reported: %+v", report.Findings)
	}
}

func TestDuplicatesWithinSection(t *testing.T) {
	s, all, sums := fixture(t, []string{"same line", "same line"}, []string{"hold on"})
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Warning, "verse1", "duplicate") {
		t.Fatalf("duplicate not reported: %+v", report.Findings)
	}
}

func TestMisspelledClicheAndBannedWord(t *testing.T) {
	s, all, sums := fixture(t, []string{"neon shadows on the wall"}, []string{"hold on"})
	s.BannedWords = []string{"wall"}
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Warning, "verse1", "stock phrase") {
		t.Fatalf("cliché not reported: %+v", report.Findings)
	}
	if !hasFinding(report, Warning, "verse1", "banned word") {
		t.Fatalf("banned word not reported: %+v", report.Findings)
	}
}

func TestOverlongLine(t *testing.T) {
	long := strings.Repeat("word ", 40)
	s, all, sums := fixture(t, []string{long}, []string{"hold on"})
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Warning, "verse1", "characters") {
		t.Fatalf("long line not reported: %+v", report.Findings)
	}
}

func TestTrailingWhitespaceUsesRawFile(t *testing.T) {
	s, all, sums := fixture(t, []string{"padded"}, []string{"hold on"})
	path := filepath.Join(s.Dir, "sections", "verse1.txt")
	if err := os.WriteFile(path, []byte("padded   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Warning, "verse1", "trailing whitespace") {
		t.Fatalf("trailing whitespace not reported: %+v", report.Findings)
	}
}

func TestMissingAndOrphanFiles(t *testing.T) {
	s, all, sums := fixture(t, []string{"line"}, []string{"hold on"})
	if err := os.Remove(filepath.Join(s.Dir, "sections", "chorus1.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "sections", "leftover.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Error, "chorus1", "cannot read") {
		t.Fatalf("missing file not reported: %+v", report.Findings)
	}
	if !hasFinding(report, Warning, "", "orphan") {
		t.Fatalf("orphan file not reported: %+v", report.Findings)
	}
}

func TestEmptySectionIsInfoAndBudgetOverrunIsWarning(t *testing.T) {
	s, all, sums := fixture(t, nil, nil)
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Info, "verse1", "not written yet") {
		t.Fatalf("empty section not reported: %+v", report.Findings)
	}

	long := make([]string, 14)
	for i := range long {
		long[i] = "line " + string(rune('a'+i))
	}
	s2, all2, sums2 := fixture(t, long, []string{"hold on"})
	report2 := Check(s2, all2, sums2, nil)
	if report2.Count(Error) != 0 {
		t.Fatalf("unexpected errors: %+v", report2.Findings)
	}
	if !hasFinding(report2, Warning, "verse1", "budget") && !hasFinding(report2, Warning, "verse1", "exceeds") {
		t.Fatalf("line budget overrun not reported: %+v", report2.Findings)
	}
}

func TestRhymeHeuristicOnlyWarnsOnVerseLikeSections(t *testing.T) {
	s, all, sums := fixture(t, []string{"The cat sat on the mat", "A dog began to bark"}, []string{"hold on"})
	report := Check(s, all, sums, nil)
	if !hasFinding(report, Info, "verse1", "end-rhyme") {
		t.Fatalf("expected an end-rhyme note: %+v", report.Findings)
	}
}

func TestFailedAndStrict(t *testing.T) {
	report := Report{}
	if report.Failed(true) {
		t.Fatal("empty report must not fail")
	}
	report.Add(Warning, "verse1", 0, "something")
	if report.Failed(false) {
		t.Fatal("warnings must not fail without --strict")
	}
	if !report.Failed(true) {
		t.Fatal("strict mode must fail on warnings")
	}
	report.Add(Error, "", 0, "broken")
	if !report.Failed(false) {
		t.Fatal("errors must always fail")
	}
}

func TestLedgerFailureNote(t *testing.T) {
	s, all, sums := fixture(t, []string{"a river runs"}, []string{"hold on"})
	events := []song.Event{{Status: song.StatusError}, {Status: song.StatusOK}}
	report := Check(s, all, sums, events)
	if !hasFinding(report, Info, "", "failed") {
		t.Fatalf("failed requests not summarised: %+v", report.Findings)
	}
}

func hasFinding(report Report, sev Severity, section, substr string) bool {
	for _, f := range report.Findings {
		if f.Severity == sev && f.Section == section && strings.Contains(f.Message, substr) {
			return true
		}
	}
	return false
}
