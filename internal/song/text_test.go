package song

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseRanges(t *testing.T) {
	got, err := ParseRanges("5-6, 2, 3-4")
	if err != nil {
		t.Fatalf("ParseRanges: %v", err)
	}
	want := []Range{{Start: 2, End: 6}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (overlaps should merge)", got, want)
	}

	for _, bad := range []string{"", "0", "3-2", "a", "1,,2", "1-"} {
		if _, err := ParseRanges(bad); err == nil {
			t.Fatalf("ParseRanges(%q) should fail", bad)
		}
	}
}

func TestNormalizeRangesKeepsDisjointSpans(t *testing.T) {
	got := NormalizeRanges([]Range{{3, 3}, {1, 1}, {5, 7}, {6, 6}})
	want := []Range{{1, 1}, {3, 3}, {5, 7}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestReplaceRangesOnlyTouchesSelection(t *testing.T) {
	before := []string{"one", "two", "three", "four", "five"}
	ranges, err := ParseRanges("2-3")
	if err != nil {
		t.Fatal(err)
	}
	after, err := ReplaceRanges(before, ranges, []string{"TWO", "THREE"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"one", "TWO", "THREE", "four", "five"}
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("got %v, want %v", after, want)
	}

	if _, err := ReplaceRanges(before, ranges, []string{"only one"}); err == nil {
		t.Fatal("a replacement with the wrong line count must be rejected")
	}
}

func TestReplaceRangesHandlesMultipleSpans(t *testing.T) {
	before := []string{"a", "b", "c", "d"}
	ranges, err := ParseRanges("1,3")
	if err != nil {
		t.Fatal(err)
	}
	after, err := ReplaceRanges(before, ranges, []string{"A", "C"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"A", "b", "C", "d"}
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("got %v, want %v", after, want)
	}
}

func TestValidateRanges(t *testing.T) {
	ranges, _ := ParseRanges("3-4")
	if err := ValidateRanges(ranges, 4); err != nil {
		t.Fatalf("range should fit: %v", err)
	}
	if err := ValidateRanges(ranges, 2); err == nil {
		t.Fatal("range past the end should fail")
	}
	if err := ValidateRanges(ranges, 0); err == nil {
		t.Fatal("empty section should fail")
	}
}

func TestHashIgnoresTrailingWhitespace(t *testing.T) {
	a := []string{"line one", "line two"}
	b := []string{"line one  ", "line two\t"}
	if Hash(a) != Hash(b) {
		t.Fatal("trailing whitespace should not change the summary hash")
	}
	if Hash(a) == Hash([]string{"line one"}) {
		t.Fatal("different content must produce a different hash")
	}
}

func TestSplitAndWriteSectionRoundTrip(t *testing.T) {
	s, err := New("t", "g", "d", nil, []string{RoleVerse, RoleChorus})
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = t.TempDir()
	if err := Scaffold(s, false); err != nil {
		t.Fatal(err)
	}
	lines := []string{"first", "", "third"}
	if err := s.WriteSection("verse1", lines); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadSection("verse1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, lines) {
		t.Fatalf("got %v, want %v", got, lines)
	}

	// A file that already ends with a newline must not gain a blank line.
	raw, err := os.ReadFile(filepath.Join(s.Dir, SectionsDir, "verse1.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "\n") != 3 {
		t.Fatalf("unexpected file body: %q", raw)
	}
}

func TestScaffoldRefusesNonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := New("t", "g", "d", nil, []string{RoleVerse})
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = dir
	if err := Scaffold(s, false); err == nil {
		t.Fatal("expected a refusal for a non-empty directory")
	}
	if err := Scaffold(s, true); err != nil {
		t.Fatalf("force should allow the write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sections", "verse1.txt")); err != nil {
		t.Fatalf("section file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, MetaFile)); err != nil {
		t.Fatalf("song.json missing: %v", err)
	}
}

func TestParseAndPresetStructure(t *testing.T) {
	roles, err := ParseStructure("verse, chorus, pre-chorus, verse, chorus, bridge-2, chorus")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{RoleVerse, RoleChorus, RolePreChorus, RoleVerse, RoleChorus, RoleBridge, RoleChorus}
	if !reflect.DeepEqual(roles, want) {
		t.Fatalf("got %v, want %v", roles, want)
	}
	if _, err := ParseStructure("verse kazoo"); err == nil {
		t.Fatal("unknown roles must be rejected")
	}
	if _, err := PresetStructure("nope"); err == nil {
		t.Fatal("unknown presets must be rejected")
	}
}

func TestNewNumbersRepeatedRoles(t *testing.T) {
	s, err := New("t", "g", "d", nil, []string{RoleVerse, RoleChorus, RoleVerse, RoleChorus})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, sec := range s.Sections {
		got = append(got, sec.ID+"/"+sec.File)
	}
	want := []string{"verse1/sections/verse1.txt", "chorus1/sections/chorus1.txt", "verse2/sections/verse2.txt", "chorus2/sections/chorus2.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLabel(t *testing.T) {
	cases := map[string]string{"verse2": "Verse 2", "prechorus1": "Pre-Chorus 1", "chorus": "Chorus"}
	for in, want := range cases {
		if got := Label(in); got != want {
			t.Fatalf("Label(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDiffShowsOnlySelection(t *testing.T) {
	before := []string{"keep", "old one", "old two", "keep too"}
	ranges, _ := ParseRanges("2-3")
	diff := Diff(before, []string{"new one", "new two"}, ranges)
	if strings.Contains(diff, "keep") {
		t.Fatalf("diff leaked unchanged lines:\n%s", diff)
	}
	for _, want := range []string{"- old one", "+ new one", "- old two", "+ new two"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("diff missing %q:\n%s", want, diff)
		}
	}
}
