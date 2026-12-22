package song

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Summary is the compressed representation of a section that other sections
// see. One line of text, plus the hash of the lyrics it describes so staleness
// is detectable without reading the file.
type Summary struct {
	Text      string    `json:"text"`
	Hash      string    `json:"hash"`
	Lines     int       `json:"lines"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Summaries is the contents of summaries.json.
type Summaries struct {
	Sections map[string]Summary `json:"sections"`
}

// LoadSummaries reads summaries.json. A missing file yields an empty set so
// that projects created before summaries existed still load.
func LoadSummaries(dir string) (Summaries, error) {
	data, err := os.ReadFile(filepath.Join(dir, SummariesFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Summaries{Sections: map[string]Summary{}}, nil
		}
		return Summaries{}, fmt.Errorf("read %s: %w", SummariesFile, err)
	}
	var s Summaries
	if err := json.Unmarshal(data, &s); err != nil {
		return Summaries{}, fmt.Errorf("parse %s: %w", SummariesFile, err)
	}
	if s.Sections == nil {
		s.Sections = map[string]Summary{}
	}
	return s, nil
}

// SaveSummaries writes summaries.json atomically.
func SaveSummaries(dir string, s Summaries) error {
	if s.Sections == nil {
		s.Sections = map[string]Summary{}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", SummariesFile, err)
	}
	data = append(data, '\n')
	return writeFileAtomic(filepath.Join(dir, SummariesFile), data, 0o644)
}

// Set records the model-provided summary for a section and refreshes its hash.
func (s *Summaries) Set(id, text string, lines []string) {
	if s.Sections == nil {
		s.Sections = map[string]Summary{}
	}
	s.Sections[id] = Summary{
		Text:      OneLine(text),
		Hash:      Hash(lines),
		Lines:     len(TrimLines(lines)),
		UpdatedAt: time.Now().UTC().Truncate(time.Second),
	}
}

// Get returns the stored summary for a section, or an empty one.
func (s Summaries) Get(id string) Summary { return s.Sections[id] }

// Stale reports whether a section's lyrics no longer match its summary hash.
func (s Summaries) Stale(id string, lines []string) bool {
	sum, ok := s.Sections[id]
	if !ok {
		return true
	}
	return sum.Hash != Hash(lines)
}

// OneLine collapses whitespace and trims a summary to a single line. Summaries
// are transmitted with every draft, so escaping newlines here prevents a
// verbose model from inflating the context it was supposed to compress.
func OneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// Event is one line of events.jsonl. The file is append-only: nothing is ever
// rewritten, so a failed request and the spend it did (or did not) incur remain
// auditable after the fact.
type Event struct {
	Time         time.Time `json:"ts"`
	Command      string    `json:"cmd"`
	Section      string    `json:"section,omitempty"`
	Action       string    `json:"action,omitempty"`
	Model        string    `json:"model,omitempty"`
	PromptTokens int       `json:"prompt_tokens,omitempty"`
	OutputTokens int       `json:"output_tokens,omitempty"`
	CostUSD      float64   `json:"cost_usd,omitempty"`
	Status       string    `json:"status"`
	Detail       string    `json:"detail,omitempty"`
	Diff         string    `json:"diff,omitempty"`
}

// Event statuses. Only StatusOK spend counts against the total cap.
const (
	StatusOK    = "ok"
	StatusError = "error"
)

// AppendEvent adds one event to the ledger. The file is opened with O_APPEND so
// concurrent invocations interleave whole lines instead of corrupting each
// other.
func AppendEvent(dir string, e Event) error {
	if e.Time.IsZero() {
		e.Time = time.Now().UTC().Truncate(time.Second)
	}
	if e.Status == "" {
		e.Status = StatusOK
	}
	data, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	path := filepath.Join(dir, EventsFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", EventsFile, err)
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("append %s: %w", EventsFile, err)
	}
	return nil
}

// ReadEvents returns every parseable event. A partially written trailing line
// (from a crash) is skipped rather than failing the whole ledger.
func ReadEvents(dir string) ([]Event, error) {
	path := filepath.Join(dir, EventsFile)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("open %s: %w", EventsFile, err)
	}
	defer f.Close()
	var events []Event
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		events = append(events, e)
	}
	if err := scanner.Err(); err != nil {
		return events, fmt.Errorf("read %s: %w", EventsFile, err)
	}
	return events, nil
}

// Spend totals successful spend across the ledger. It is the value checked
// against max_cost_total_usd before a request is sent.
func Spend(events []Event) float64 {
	var total float64
	for _, e := range events {
		if e.Status == StatusOK {
			total += e.CostUSD
		}
	}
	return total
}

// Usage sums prompt and output tokens across successful events.
func Usage(events []Event) (prompt, output int) {
	for _, e := range events {
		if e.Status != StatusOK {
			continue
		}
		prompt += e.PromptTokens
		output += e.OutputTokens
	}
	return prompt, output
}

// RecordSection persists a section, refreshes its summary, bumps the song
// revision, and appends an event, in that order. Centralising the sequence keeps
// draft and tweak consistent: a crash between steps can leave a stale summary,
// which lint reports, but never a lost lyric or a forged ledger entry.
func (s *Song) RecordSection(id string, lines []string, summary string, ev Event) error {
	if err := s.WriteSection(id, lines); err != nil {
		return err
	}
	sums, err := LoadSummaries(s.Dir)
	if err != nil {
		return err
	}
	sums.Set(id, summary, lines)
	if err := SaveSummaries(s.Dir, sums); err != nil {
		return err
	}
	s.Revision++
	if err := s.Save(); err != nil {
		return err
	}
	return AppendEvent(s.Dir, ev)
}
