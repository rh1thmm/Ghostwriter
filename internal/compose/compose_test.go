package compose

import (
	"strings"
	"testing"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/song"
)

func testSong(t *testing.T) *song.Song {
	t.Helper()
	s, err := song.New("Gravel Road", "indie folk", "leaving town", []string{"river", "gravel"},
		[]string{song.RoleVerse, song.RoleChorus, song.RoleVerse})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testContext(t *testing.T) Context {
	t.Helper()
	s := testSong(t)
	all := map[string][]string{
		"verse1":  {"I packed the porch light in a jar", "and left the rest to figure out"},
		"chorus1": {"Hold the river in your hands", "it runs anyway"},
		"verse2":  nil,
	}
	sums := song.Summaries{Sections: map[string]song.Summary{
		"verse1":  {Text: "Packing up and leaving before dawn."},
		"chorus1": {Text: "The river as a thing you cannot hold."},
	}}
	return Context{
		Song: s, Section: song.Section{ID: "verse2", Role: song.RoleVerse},
		Lines: nil, Summaries: sums, All: all,
	}
}

func TestDraftMessagesCompressOtherSections(t *testing.T) {
	c := testContext(t)
	msgs := DraftMessages(c, "", false)
	if len(msgs) != 2 || msgs[0].Role != "system" || msgs[1].Role != "user" {
		t.Fatalf("unexpected message shape: %+v", msgs)
	}
	user := msgs[1].Content
	if !strings.Contains(user, "Packing up and leaving before dawn.") {
		t.Fatal("summary of verse1 missing")
	}
	if strings.Contains(user, "I packed the porch light in a jar") {
		t.Fatal("full text of an untargeted section leaked into the prompt")
	}
	if !strings.Contains(user, "it runs anyway") {
		t.Fatal("the previous section's last line should be present as a lead-in")
	}
	if !strings.Contains(user, "title: Gravel Road") || !strings.Contains(user, "keywords: river, gravel") {
		t.Fatal("song identity missing from the prompt")
	}
	if !strings.Contains(user, "target 4 lines") {
		t.Fatal("line budget missing from the prompt")
	}
}

func TestDraftMessagesIncludeTargetAndInstruction(t *testing.T) {
	c := testContext(t)
	c.Section = song.Section{ID: "chorus1", Role: song.RoleChorus}
	c.Lines = c.All["chorus1"]
	msgs := DraftMessages(c, "make the hook land harder", false)
	user := msgs[1].Content
	if !strings.Contains(user, "Hold the river in your hands") {
		t.Fatal("target section text should be sent in full")
	}
	if !strings.Contains(user, "PREVIOUS VERSION") {
		t.Fatal("an existing section should be shown as the rejected previous version")
	}
	if strings.Index(user, "INSTRUCTION") > strings.Index(user, "PREVIOUS VERSION") {
		t.Fatal("the instruction should be read before the previous version")
	}
	if !strings.Contains(user, "make the hook land harder") {
		t.Fatal("instruction missing")
	}
}

func TestDraftMessagesFreshHidesPreviousVersion(t *testing.T) {
	c := testContext(t)
	c.Section = song.Section{ID: "chorus1", Role: song.RoleChorus}
	c.Lines = c.All["chorus1"]
	msgs := DraftMessages(c, "new direction", true)
	user := msgs[1].Content
	if strings.Contains(user, "Hold the river in your hands") {
		t.Fatal("--fresh must not send the previous version")
	}
	if !strings.Contains(user, "NEW TAKE") {
		t.Fatalf("fresh marker missing:\n%s", user)
	}
	if strings.Contains(user, "PREVIOUS VERSION") {
		t.Fatal("fresh prompt should not refer to a previous version")
	}
}

func TestDraftMessagesRedraftDemandsNewLines(t *testing.T) {
	c := testContext(t)
	c.Section = song.Section{ID: "chorus1", Role: song.RoleChorus}
	c.Lines = c.All["chorus1"]
	user := DraftMessages(c, "", false)[1].Content
	if !strings.Contains(user, "Every line must be newly written") {
		t.Fatalf("redraft prompt does not demand new lines:\n%s", user)
	}
}

func TestTweakMessagesExposeNumberedSelection(t *testing.T) {
	c := testContext(t)
	c.Section = song.Section{ID: "verse1", Role: song.RoleVerse}
	c.Lines = []string{"one", "two", "three", "four", "five"}
	ranges, err := song.ParseRanges("2-3")
	if err != nil {
		t.Fatal(err)
	}
	msgs := TweakMessages(c, ranges, "sharper image")
	user := msgs[1].Content
	for _, want := range []string{">>  2 | two", ">>  3 | three", "  1 | one", "  4 | four", "replace lines: 2-3 (2 lines total)"} {
		if !strings.Contains(user, want) {
			t.Fatalf("tweak prompt missing %q:\n%s", want, user)
		}
	}
	if strings.Contains(user, "  5 | five") {
		t.Fatal("lines beyond one unit of context should not be sent")
	}
}

func TestParseSectionVariants(t *testing.T) {
	cases := map[string]struct {
		in       string
		wantLine int
		wantSumm string
	}{
		"json":           {`{"summary":"a line","lines":["one","two"]}`, 2, "a line"},
		"fenced json":    {"```json\n{\"summary\":\"s\",\"lines\":[\"one\"]}\n```", 1, "s"},
		"prose wrapped":  {"Here you go: {\"lines\": [\"one\", \"two\"], \"summary\": \"s\"} enjoy", 2, "s"},
		"lines as text":  {`{"summary":"s","lines":"one\ntwo"}`, 2, "s"},
		"plain fallback": {"one\ntwo\n", 2, "one"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res, err := ParseSection(tc.in)
			if err != nil {
				t.Fatalf("ParseSection: %v", err)
			}
			if len(res.Lines) != tc.wantLine {
				t.Fatalf("lines = %v", res.Lines)
			}
			if res.Summary != tc.wantSumm {
				t.Fatalf("summary = %q, want %q", res.Summary, tc.wantSumm)
			}
		})
	}
}

func TestParseSectionRejectsEmpty(t *testing.T) {
	if _, err := ParseSection("  \n"); err == nil {
		t.Fatal("expected an error for an empty reply")
	}
}

func TestParseSectionNormalizes(t *testing.T) {
	res, err := ParseSection(`{"lines":["  spaced   out  ","","second\tline"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.Lines[0] != "spaced out" || res.Lines[1] != "second line" || len(res.Lines) != 2 {
		t.Fatalf("lines = %q", res.Lines)
	}
}

func TestParseRouter(t *testing.T) {
	for in, want := range map[string]config.Tier{
		`{"tier":"premium","why":"hook"}`: config.TierPremium,
		`{"tier":"draft"}`:                config.TierDraft,
		`{"tier":"gold"}`:                 config.TierDraft,
		`garbage`:                         config.TierDraft,
		`{"tier":"router"}`:               config.TierDraft,
	} {
		if got, _ := ParseRouter(in); got != want {
			t.Fatalf("ParseRouter(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHeuristicTier(t *testing.T) {
	cases := []struct {
		role, instruction string
		want              config.Tier
	}{
		{song.RoleVerse, "", config.TierDraft},
		{song.RoleVerse, "tighten the cadence", config.TierPremium},
		{song.RoleChorus, "", config.TierPremium},
		{song.RoleChorus, "change one word", config.TierDraft},
		{song.RoleBridge, "rhyme alternatives", config.TierDraft},
	}
	for _, tc := range cases {
		if got := HeuristicTier(tc.role, tc.instruction); got != tc.want {
			t.Fatalf("HeuristicTier(%q,%q) = %q, want %q", tc.role, tc.instruction, got, tc.want)
		}
	}
}

func TestSongBlockHandlesMissingMetadata(t *testing.T) {
	s, err := song.New("", "", "", nil, []string{song.RoleVerse})
	if err != nil {
		t.Fatal(err)
	}
	block := SongBlock(s)
	for _, want := range []string{"title: (untitled)", "genre: (unspecified)", "direction: (unspecified)"} {
		if !strings.Contains(block, want) {
			t.Fatalf("missing %q in:\n%s", want, block)
		}
	}
}
