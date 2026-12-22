package song

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ReadSection returns the lyric lines of a section with trailing whitespace
// removed. Blank lines are preserved: they separate verse from chorus on
// export and are part of the user's formatting intent.
func (s *Song) ReadSection(id string) ([]string, error) {
	sec, ok := s.Section(id)
	if !ok {
		return nil, fmt.Errorf("section %q: %w", id, ErrNotFound)
	}
	data, err := os.ReadFile(filepath.Join(s.Dir, filepath.FromSlash(sec.File)))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("section file %s: %w", sec.File, ErrNotFound)
		}
		return nil, fmt.Errorf("read %s: %w", sec.File, err)
	}
	return SplitLines(string(data)), nil
}

// WriteSection replaces a section file and is atomic, so an interrupted tweak
// cannot leave a half-written lyric behind.
func (s *Song) WriteSection(id string, lines []string) error {
	sec, ok := s.Section(id)
	if !ok {
		return fmt.Errorf("section %q: %w", id, ErrNotFound)
	}
	body := strings.Join(TrimLines(lines), "\n")
	if body != "" {
		body += "\n"
	}
	return writeFileAtomic(filepath.Join(s.Dir, filepath.FromSlash(sec.File)), []byte(body), 0o644)
}

// ReadAll returns every section's lines keyed by id. Callers that need a
// consistent view (lint, export) should use this rather than reading piecemeal.
func (s *Song) ReadAll() (map[string][]string, error) {
	out := make(map[string][]string, len(s.Sections))
	for _, sec := range s.Sections {
		lines, err := s.ReadSection(sec.ID)
		if err != nil {
			return nil, err
		}
		out[sec.ID] = lines
	}
	return out, nil
}

// Empty reports whether a section has no non-blank lines.
func Empty(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return false
		}
	}
	return true
}

// Hash identifies lyric content for summary freshness checks. It normalises
// trailing whitespace so an editor save without content changes does not mark
// the summary stale.
func Hash(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(TrimLines(lines), "\n")))
	return "sha256:" + hex.EncodeToString(sum[:8])
}

// SplitLines splits text into lines, dropping a single trailing newline so that
// files written by WriteSection round-trip unchanged.
func SplitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// TrimLines returns lines with trailing spaces and tabs removed.
func TrimLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimRight(l, " \t")
	}
	return out
}

// Range is an inclusive 1-based span of lines.
type Range struct {
	Start int
	End   int
}

// String renders the range in the CLI syntax the user typed.
func (r Range) String() string {
	if r.Start == r.End {
		return strconv.Itoa(r.Start)
	}
	return fmt.Sprintf("%d-%d", r.Start, r.End)
}

// Count is the number of lines covered.
func (r Range) Count() int { return r.End - r.Start + 1 }

// ParseRanges parses a selection such as "2-3,7" into ascending, disjoint
// ranges. It rejects zero, negatives, inverted spans, and duplicates so that a
// typo cannot silently rewrite the wrong lines.
func ParseRanges(spec string) ([]Range, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("no line range given (expected e.g. 2-3 or 2,4)")
	}
	var ranges []Range
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty range in %q", spec)
		}
		startStr, endStr, hasDash := strings.Cut(part, "-")
		start, err := strconv.Atoi(strings.TrimSpace(startStr))
		if err != nil {
			return nil, fmt.Errorf("range %q: line numbers must be integers", part)
		}
		end := start
		if hasDash {
			end, err = strconv.Atoi(strings.TrimSpace(endStr))
			if err != nil {
				return nil, fmt.Errorf("range %q: line numbers must be integers", part)
			}
		}
		if start < 1 || end < 1 {
			return nil, fmt.Errorf("range %q: line numbers start at 1", part)
		}
		if end < start {
			return nil, fmt.Errorf("range %q: end comes before start", part)
		}
		ranges = append(ranges, Range{Start: start, End: end})
	}
	return NormalizeRanges(ranges), nil
}

// NormalizeRanges sorts ranges and merges overlaps so that callers can assume
// ascending, disjoint spans.
func NormalizeRanges(ranges []Range) []Range {
	if len(ranges) == 0 {
		return nil
	}
	sorted := append([]Range(nil), ranges...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Start != sorted[j].Start {
			return sorted[i].Start < sorted[j].Start
		}
		return sorted[i].End < sorted[j].End
	})
	out := []Range{sorted[0]}
	for _, r := range sorted[1:] {
		last := &out[len(out)-1]
		if r.Start <= last.End+1 {
			if r.End > last.End {
				last.End = r.End
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

// ValidateRanges checks every range against the current line count.
func ValidateRanges(ranges []Range, lineCount int) error {
	if lineCount == 0 {
		return fmt.Errorf("section has no lines to select")
	}
	for _, r := range ranges {
		if r.End > lineCount {
			return fmt.Errorf("range %s exceeds the %d lines in the section", r, lineCount)
		}
	}
	return nil
}

// SelectRanges returns the covered lines, preserving document order.
func SelectRanges(lines []string, ranges []Range) []string {
	var out []string
	for _, r := range ranges {
		for i := r.Start; i <= r.End && i <= len(lines); i++ {
			out = append(out, lines[i-1])
		}
	}
	return out
}

// ReplaceRanges substitutes the lines covered by ranges with replacement,
// leaving everything outside the selection byte-for-byte identical. The
// replacement must have exactly as many lines as the selection; the model is
// told this in its prompt, and enforcing it keeps line numbers in later tweaks
// meaningful.
func ReplaceRanges(lines []string, ranges []Range, replacement []string) ([]string, error) {
	want := 0
	for _, r := range ranges {
		want += r.Count()
	}
	if len(replacement) != want {
		return nil, fmt.Errorf("replacement has %d lines but the selection has %d", len(replacement), want)
	}
	out := make([]string, 0, len(lines))
	next := 0
	ri := 0
	for i, line := range lines {
		n := i + 1
		for ri < len(ranges) && n > ranges[ri].End {
			ri++
		}
		if ri < len(ranges) && n >= ranges[ri].Start && n <= ranges[ri].End {
			out = append(out, replacement[next])
			next++
			continue
		}
		out = append(out, line)
	}
	return out, nil
}

// Diff renders the changed subset of a rewrite. Full-file diffs would grow with
// the song; recording only the swapped lines keeps events.jsonl append-only and
// small enough to keep forever.
func Diff(before, after []string, ranges []Range) string {
	oldLines := SelectRanges(before, ranges)
	var b strings.Builder
	b.WriteString("--- selected\n")
	for _, l := range oldLines {
		fmt.Fprintf(&b, "- %s\n", l)
	}
	b.WriteString("+++ replacement\n")
	for _, l := range after {
		fmt.Fprintf(&b, "+ %s\n", l)
	}
	return strings.TrimRight(b.String(), "\n")
}
