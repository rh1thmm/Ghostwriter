// Package compose turns a song directory into the smallest prompt that can
// produce the next lyric, and turns the model's reply back into lines.
//
// The compression rule is simple: the target section travels in full, every
// other section travels as its one-line summary plus a hash, and the target's
// immediate predecessor contributes only its last line for continuity. On a
// twenty-iteration song that keeps every request roughly the same size as the
// first one instead of replaying the whole history.
package compose

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/llm"
	"github.com/drhythm/ghostwriter/internal/song"
)

// Mode selects which prompt template is built.
type Mode string

// Prompt modes.
const (
	ModeDraft  Mode = "draft"
	ModeTweak  Mode = "tweak"
	ModeRouter Mode = "router"
)

// Context is everything a prompt needs. Callers populate it from disk so that
// prompt building stays a pure function and can be tested without a song
// directory.
type Context struct {
	Song        *song.Song
	Section     song.Section
	Lines       []string
	Summaries   song.Summaries
	All         map[string][]string
	Instruction string
}

// Result is one model reply after parsing.
type Result struct {
	Summary string
	Lines   []string
	// Raw is the provider reply, kept for error messages and the ledger.
	Raw string
}

// MaxLineRunes bounds a single lyric line. Longer output is wrapped by the
// provider at an arbitrary point, which breaks line-targeted tweaks; rejecting
// it early is cheaper than discovering it later.
const MaxLineRunes = 160

const styleRules = `Rules:
- Write lyrics, not prose about lyrics. No titles, no labels, no markdown fences.
- Concrete images beat abstractions. Avoid stock filler such as "neon", "shadows", "echoes", "symphony".
- Keep every line singable in one breath: at most 12 words.
- Never repeat a line that already appears in another section.
- Honor the direction and keywords unless the INSTRUCTION explicitly overrides them.`

// draftSystem is the instruction for full-section generation. The JSON envelope
// exists so the summary comes back in the same call that returns the lyrics,
// which is what keeps subsequent drafts cheap.
const draftSystem = `You are ghostwriter, a lyricist drafting one section of a song.
When a previous version is shown, treat it as a rejected draft, not a template.
Reply with a single JSON object and nothing else:
{"summary": "<one line, max 20 words, describing what this section says>", "lines": ["<line>", "<line>"]}
The "lines" array is the finished section, one array entry per lyric line.
` + styleRules

const tweakSystem = `You are ghostwriter, revising specific numbered lines of a song section.
Reply with a single JSON object and nothing else:
{"summary": "<one line, max 20 words, describing the revised section>", "lines": ["<replacement>"]}
The "lines" array must contain exactly one entry for each line you were asked to replace, in order.
Do not rewrite, reorder, or return any line outside the requested selection.
` + styleRules

const routerSystem = `You are ghostwriter's routing model. Pick the cheapest model tier that can satisfy the request.
Reply with a single JSON object and nothing else:
{"tier": "draft" | "premium", "why": "<max 12 words>"}
Choose "premium" only for: locking a hook, tightening complex cadence or meter, or a final polish sweep.
Choose "draft" for everything else, including first drafts, verse lines, rhyme alternatives, and rerolls.
When uncertain, choose "draft".`

// DraftMessages builds the prompt for a fresh or replacement section. An empty
// Lines slice means the section is unwritten. A non-empty Lines slice is shown
// as the previous version unless fresh is true.
//
// fresh exists because showing the previous draft anchors a small model: asked
// to rewrite, it paraphrases itself and the "new" take is nearly identical. A
// fresh prompt hides that text and asks for new lines from the brief alone.
func DraftMessages(c Context, instruction string, fresh bool) []llm.Message {
	role := c.Section.Role
	if role == "" && c.Song != nil {
		role = c.Song.RoleOf(c.Section.ID)
	}
	var b strings.Builder
	b.WriteString("SECTION\n")
	fmt.Fprintf(&b, "id: %s\nrole: %s\nline_budget: target %d lines, maximum %d\n\n",
		c.Section.ID, role, song.DefaultLines(role), song.MaxLines(role))

	b.WriteString(SongBlock(c.Song))
	b.WriteString(ContextBlock(c))

	// The instruction goes before the previous draft so the model reads the
	// brief first and the rejected text second, not the other way around.
	if instruction != "" {
		fmt.Fprintf(&b, "\nINSTRUCTION (this overrides the previous version)\n%s\n", strings.TrimSpace(instruction))
	}

	existing := nonBlank(c.Lines)
	switch {
	case fresh && len(existing) > 0:
		b.WriteString("\nNEW TAKE\nThe previous version is deliberately hidden. Write new lines from the brief.\n")
	case len(existing) > 0:
		b.WriteString("\nPREVIOUS VERSION (rejected; do not paraphrase it)\n")
		for _, l := range existing {
			fmt.Fprintf(&b, "%s\n", l)
		}
		b.WriteString("Every line must be newly written. Keeping a line is only acceptable\n" +
			"if it already satisfies the instruction perfectly.\n")
	}
	return []llm.Message{
		{Role: "system", Content: draftSystem},
		{Role: "user", Content: b.String()},
	}
}

// TweakMessages builds a prompt that exposes only the selected lines with their
// absolute line numbers. Sending the numbers is what lets a later tweak address
// the same position after the file has changed elsewhere.
func TweakMessages(c Context, ranges []song.Range, instruction string) []llm.Message {
	var b strings.Builder
	b.WriteString("SECTION\n")
	fmt.Fprintf(&b, "id: %s\nrole: %s\nline_budget: target %d lines, maximum %d\n\n",
		c.Section.ID, c.Section.Role, song.DefaultLines(c.Section.Role), song.MaxLines(c.Section.Role))

	b.WriteString(SongBlock(c.Song))

	// The selection is shown in place, surrounded by one line of context on
	// each side where it exists, so the model can keep the surrounding meter.
	selected := map[int]bool{}
	for _, r := range ranges {
		for i := r.Start; i <= r.End; i++ {
			selected[i] = true
		}
	}
	first, last := ranges[0].Start, ranges[len(ranges)-1].End
	b.WriteString("\nSECTION LINES (number | text; >> marks the selection to replace)\n")
	for i, line := range c.Lines {
		n := i + 1
		if n < first-1 || n > last+1 {
			continue
		}
		marker := "  "
		if selected[n] {
			marker = ">>"
		}
		fmt.Fprintf(&b, "%s %2d | %s\n", marker, n, line)
	}

	b.WriteString("\nSELECTION\n")
	parts := make([]string, len(ranges))
	for i, r := range ranges {
		parts[i] = r.String()
	}
	fmt.Fprintf(&b, "replace lines: %s (%d lines total)\n", strings.Join(parts, ", "), count(ranges))

	b.WriteString(ContextBlock(c))
	if instruction != "" {
		fmt.Fprintf(&b, "\nINSTRUCTION\n%s\n", strings.TrimSpace(instruction))
	}
	b.WriteString("\nReturn exactly the replacement lines, one JSON array entry per substituted line.\n")

	return []llm.Message{
		{Role: "system", Content: tweakSystem},
		{Role: "user", Content: b.String()},
	}
}

// RouterMessages asks the cheap model which tier should handle the work. It
// receives summaries and the intent, never full lyrics, so routing costs a
// fraction of the draft it selects.
func RouterMessages(c Context, intent string) []llm.Message {
	var b strings.Builder
	b.WriteString(SongBlock(c.Song))
	b.WriteString("\nTARGET\n")
	fmt.Fprintf(&b, "section: %s (%s)\n", c.Section.ID, c.Section.Role)
	fmt.Fprintf(&b, "lines written: %d\n", len(nonBlank(c.Lines)))
	if existing := nonBlank(c.Lines); len(existing) > 0 {
		fmt.Fprintf(&b, "first line: %s\n", existing[0])
		fmt.Fprintf(&b, "last line: %s\n", existing[len(existing)-1])
	}
	b.WriteString(ContextBlock(c))
	if intent != "" {
		fmt.Fprintf(&b, "\nINTENT\n%s\n", strings.TrimSpace(intent))
	}
	return []llm.Message{
		{Role: "system", Content: routerSystem},
		{Role: "user", Content: b.String()},
	}
}

// SongBlock renders the identity fields shared by every prompt.
func SongBlock(s *song.Song) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("SONG\n")
	fmt.Fprintf(&b, "title: %s\n", fallback(s.Title, "(untitled)"))
	fmt.Fprintf(&b, "genre: %s\n", fallback(s.Genre, "(unspecified)"))
	fmt.Fprintf(&b, "direction: %s\n", fallback(s.Direction, "(unspecified)"))
	if len(s.Keywords) > 0 {
		fmt.Fprintf(&b, "keywords: %s\n", strings.Join(s.Keywords, ", "))
	}
	if len(s.BannedWords) > 0 {
		fmt.Fprintf(&b, "banned words: %s\n", strings.Join(s.BannedWords, ", "))
	}
	ids := make([]string, len(s.Sections))
	for i, sec := range s.Sections {
		ids[i] = fmt.Sprintf("%s (%s)", sec.ID, sec.Role)
	}
	fmt.Fprintf(&b, "structure: %s\n", strings.Join(ids, " -> "))
	return b.String()
}

// ContextBlock renders the compressed view of everything except the target
// section: one summary line per section, in structure order.
func ContextBlock(c Context) string {
	var b strings.Builder
	b.WriteString("\nOTHER SECTIONS (one-line summaries; do not expand)\n")
	wrote := false
	for _, sec := range c.Song.Sections {
		if sec.ID == c.Section.ID {
			continue
		}
		text := ""
		if sum, ok := c.Summaries.Sections[sec.ID]; ok {
			text = sum.Text
		}
		if text == "" {
			if lines := nonBlank(c.All[sec.ID]); len(lines) > 0 {
				// Summaries can lag behind a manual edit. The first line is a
				// free, honest fallback; it costs a few tokens, not a call.
				text = "starts: " + truncate(lines[0], 90)
			} else {
				text = "(not written yet)"
			}
		}
		fmt.Fprintf(&b, "%s: %s\n", sec.ID, song.OneLine(text))
		wrote = true
	}
	if !wrote {
		b.WriteString("(none)\n")
	}

	// A single lead-in line from the previous section gives the model a bridge
	// without shipping that section's full text.
	if idx := c.Song.Index(c.Section.ID); idx > 0 {
		prev := c.Song.Sections[idx-1]
		if lines := nonBlank(c.All[prev.ID]); len(lines) > 0 {
			fmt.Fprintf(&b, "\nLEAD-IN (last line of %s; continue from it, do not repeat it)\n%s\n",
				prev.ID, lines[len(lines)-1])
		}
	}
	return b.String()
}

// ParseSection extracts the summary and lines from a draft or tweak reply.
// Providers occasionally wrap JSON in a fence or add a sentence before it, so
// the object is located rather than assumed to start at byte zero. If no JSON
// object is present, the reply is treated as plain lines, preserving work the
// user paid for.
func ParseSection(content string) (Result, error) {
	raw := strings.TrimSpace(content)
	res := Result{Raw: raw}
	if obj, ok := extractJSONObject(raw); ok {
		var payload struct {
			Summary string          `json:"summary"`
			Lines   json.RawMessage `json:"lines"`
		}
		if err := json.Unmarshal(obj, &payload); err == nil {
			res.Summary = song.OneLine(payload.Summary)
			if lines, err := decodeLines(payload.Lines); err == nil {
				res.Lines = lines
			}
		}
	}
	if len(res.Lines) == 0 {
		res.Lines = plainLines(raw)
	}
	res.Lines = normalizeLines(res.Lines)
	if len(res.Lines) == 0 {
		return res, errors.New("model returned no lyric lines")
	}
	if res.Summary == "" {
		res.Summary = truncate(res.Lines[0], 90)
	}
	return res, nil
}

// ParseRouter extracts the tier choice from a router reply. Unparsable output
// degrades to the draft tier, which is the cheap and safe failure.
func ParseRouter(content string) (tier config.Tier, why string) {
	if obj, ok := extractJSONObject(strings.TrimSpace(content)); ok {
		var payload struct {
			Tier string `json:"tier"`
			Why  string `json:"why"`
		}
		if err := json.Unmarshal(obj, &payload); err == nil {
			if t, err := config.ParseTier(payload.Tier); err == nil && (t == config.TierDraft || t == config.TierPremium) {
				return t, song.OneLine(payload.Why)
			}
		}
	}
	return config.TierDraft, ""
}

// HeuristicTier chooses a tier without a network call. It is used when routing
// is disabled and as the fallback when the router call fails; it encodes the
// same rule the router prompt states, so behaviour does not change wildly
// between the two paths.
func HeuristicTier(role, instruction string) config.Tier {
	lower := strings.ToLower(instruction)
	for _, signal := range []string{"polish", "hook", "cadence", "meter", "final pass", "single", "radio"} {
		if strings.Contains(lower, signal) {
			return config.TierPremium
		}
	}
	switch role {
	case song.RoleChorus, song.RoleHook:
		// A chorus is the one section where quality compounds across the song,
		// so an untouched chorus with no instruction gets the better model.
		if strings.TrimSpace(instruction) == "" {
			return config.TierPremium
		}
	}
	return config.TierDraft
}

func decodeLines(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing lines")
	}
	var lines []string
	if err := json.Unmarshal(raw, &lines); err == nil {
		return lines, nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return song.SplitLines(single), nil
	}
	return nil, errors.New("lines is neither a string nor an array of strings")
}

func plainLines(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var out []string
	for _, line := range song.SplitLines(raw) {
		line = strings.TrimSpace(line)
		switch {
		case line == "", line == "```", strings.HasPrefix(line, "```"):
			continue
		}
		out = append(out, line)
	}
	return out
}

func normalizeLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		line = strings.TrimRight(line, " \t")
		if line == "" {
			continue
		}
		out = append(out, truncate(line, MaxLineRunes))
	}
	return out
}

// extractJSONObject returns the outermost {...} span of s. It is intentionally
// not a parser: a reply that contains prose before and after the object still
// works, which many providers produce despite being asked not to.
func extractJSONObject(s string) ([]byte, bool) {
	start := strings.IndexAny(s, "{")
	if start < 0 {
		return nil, false
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return []byte(s[start : i+1]), true
			}
		}
	}
	return nil, false
}

// RenderMessages formats a message list for --dry-run and for debugging prompt
// growth between iterations.
func RenderMessages(msgs []llm.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		fmt.Fprintf(&b, "### %s\n%s\n\n", strings.ToUpper(m.Role), m.Content)
	}
	return strings.TrimRight(b.String(), "\n")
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

func count(ranges []song.Range) int {
	n := 0
	for _, r := range ranges {
		n += r.Count()
	}
	return n
}

func fallback(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
