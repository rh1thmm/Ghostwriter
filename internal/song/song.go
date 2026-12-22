// Package song owns the on-disk lyric project: song.json, the plain-text files
// under sections/, summaries.json, and the append-only events.jsonl ledger.
//
// The layout exists to keep iteration cheap. Only the section being written is
// sent in full; every other section is represented by a one-line summary and a
// hash. Line-targeted tweaks send the numbered lines they touch plus those
// summaries, so a tenth revision costs roughly the same as the first.
package song

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// File names inside a song directory.
const (
	MetaFile      = "song.json"
	SummariesFile = "summaries.json"
	EventsFile    = "events.jsonl"
	SectionsDir   = "sections"
)

// Roles are the structural kinds ghostwriter understands. The role decides the
// default line budget and how a section is labelled on export.
const (
	RoleIntro     = "intro"
	RoleVerse     = "verse"
	RolePreChorus = "prechorus"
	RoleChorus    = "chorus"
	RoleBridge    = "bridge"
	RoleOutro     = "outro"
	RoleHook      = "hook"
	RoleTag       = "tag"
)

// Presets are the structures offered during onboarding. They are ordered from
// shortest to longest so the index doubles as a sensible default.
var Presets = []struct {
	Name     string
	Sections []string
}{
	{"verse-chorus", []string{RoleVerse, RoleChorus, RoleVerse, RoleChorus}},
	{"verse-chorus-bridge", []string{RoleVerse, RoleChorus, RoleVerse, RoleChorus, RoleBridge, RoleChorus}},
	{"full", []string{RoleIntro, RoleVerse, RolePreChorus, RoleChorus, RoleVerse, RoleChorus, RoleBridge, RoleChorus, RoleOutro}},
}

// Section is one structural slot of the song. File is always relative to the
// song directory so the directory can be moved or copied without rewrites.
type Section struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	File string `json:"file"`
}

// Song is the contents of song.json. It holds only what the model needs to stay
// on brief: identity, direction, and structure. Lyrics live in sections/.
type Song struct {
	Title       string    `json:"title"`
	Genre       string    `json:"genre"`
	Direction   string    `json:"direction"`
	Keywords    []string  `json:"keywords,omitempty"`
	BannedWords []string  `json:"banned_words,omitempty"`
	Sections    []Section `json:"sections"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	Revision    int       `json:"revision"`

	// Dir is the song directory and is not serialised.
	Dir string `json:"-"`
}

// ErrNotFound reports a missing song directory or a section id that the song
// does not define.
var ErrNotFound = errors.New("not found")

// New builds an in-memory song with the given structure and the current time.
// It does not touch disk; Scaffold writes it.
func New(title, genre, direction string, keywords []string, structure []string) (*Song, error) {
	now := time.Now().UTC().Truncate(time.Second)
	s := &Song{
		Title:     strings.TrimSpace(title),
		Genre:     strings.TrimSpace(genre),
		Direction: strings.TrimSpace(direction),
		Keywords:  keywords,
		CreatedAt: now,
		UpdatedAt: now,
		Revision:  1,
	}
	for _, role := range structure {
		if !IsRole(role) {
			return nil, fmt.Errorf("unknown section role %q", role)
		}
		s.Sections = append(s.Sections, Section{ID: nextID(s.Sections, role), Role: role})
	}
	for i := range s.Sections {
		s.Sections[i].File = filepath.ToSlash(filepath.Join(SectionsDir, s.Sections[i].ID+".txt"))
	}
	return s, nil
}

// IsRole reports whether role is a structural kind ghostwriter knows.
func IsRole(role string) bool {
	switch role {
	case RoleIntro, RoleVerse, RolePreChorus, RoleChorus, RoleBridge, RoleOutro, RoleHook, RoleTag:
		return true
	}
	return false
}

var digitSuffix = regexp.MustCompile(`[0-9]+$`)

// ParseStructure turns a user-typed structure such as
// "verse chorus verse chorus bridge chorus" into role names. "pre-chorus" and
// "pre chorus" are both normalised to prechorus, and numeric suffixes are
// dropped because New numbers repeated roles itself.
func ParseStructure(spec string) ([]string, error) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "" {
		return nil, errors.New("structure is empty")
	}
	spec = strings.ReplaceAll(spec, "pre-chorus", "prechorus")
	spec = strings.ReplaceAll(spec, "pre_chorus", "prechorus")
	spec = strings.ReplaceAll(spec, "-", " ")
	fields := strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/' || r == ' ' || r == '\t'
	})
	if len(fields) == 0 {
		return nil, errors.New("structure is empty")
	}
	roles := make([]string, 0, len(fields))
	for _, f := range fields {
		f = digitSuffix.ReplaceAllString(f, "")
		if f == "" {
			// "bridge 2" and "verse2" both mean the role, numbered by New.
			// A bare number with nothing before it is still an error.
			if len(roles) == 0 {
				return nil, errors.New("structure starts with a number")
			}
			continue
		}
		if !IsRole(f) {
			return nil, fmt.Errorf("unknown section %q", f)
		}
		roles = append(roles, f)
	}
	return roles, nil
}

// PresetStructure returns the role list for a preset name, or an error naming
// the presets that exist.
func PresetStructure(name string) ([]string, error) {
	for _, p := range Presets {
		if p.Name == name {
			return append([]string(nil), p.Sections...), nil
		}
	}
	names := make([]string, len(Presets))
	for i, p := range Presets {
		names[i] = p.Name
	}
	return nil, fmt.Errorf("unknown preset %q (have %s)", name, strings.Join(names, ", "))
}

func nextID(existing []Section, role string) string {
	n := 0
	for _, sec := range existing {
		if sec.Role == role {
			n++
		}
	}
	return role + strconv.Itoa(n+1)
}

// Load reads song.json from dir and resolves section file paths against it.
func Load(dir string) (*Song, error) {
	path := filepath.Join(dir, MetaFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w (run 'ghostwriter init' first)", path, ErrNotFound)
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var s Song
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	s.Dir = dir
	if len(s.Sections) == 0 {
		return nil, fmt.Errorf("%s: no sections defined", path)
	}
	return &s, nil
}

// Save writes song.json atomically and stamps UpdatedAt. It does not bump
// Revision; callers do that when lyric content changes.
func (s *Song) Save() error {
	if s.Dir == "" {
		return errors.New("song: no directory set")
	}
	s.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	return s.write()
}

func (s *Song) write() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", MetaFile, err)
	}
	data = append(data, '\n')
	return writeFileAtomic(filepath.Join(s.Dir, MetaFile), data, 0o644)
}

// Scaffold creates the song directory and its four artefacts. It refuses to
// reuse a non-empty directory unless force is true, because overwriting an
// existing lyric project is never recoverable.
func Scaffold(s *Song, force bool) error {
	dir := s.Dir
	if dir == "" {
		return errors.New("song: no directory set")
	}
	if entries, err := os.ReadDir(dir); err == nil && !force {
		if len(entries) > 0 {
			return fmt.Errorf("directory %s is not empty (use --force to add the song files anyway)", dir)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, SectionsDir), 0o755); err != nil {
		return fmt.Errorf("create sections directory: %w", err)
	}
	for _, sec := range s.Sections {
		p := filepath.Join(dir, filepath.FromSlash(sec.File))
		if _, err := os.Stat(p); err == nil {
			continue // keep existing lyrics
		}
		if err := writeFileAtomic(p, nil, 0o644); err != nil {
			return err
		}
	}
	if err := s.write(); err != nil {
		return err
	}
	if err := SaveSummaries(dir, Summaries{}); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, EventsFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", EventsFile, err)
	}
	return f.Close()
}

// Section looks up a section by id.
func (s *Song) Section(id string) (Section, bool) {
	for _, sec := range s.Sections {
		if sec.ID == id {
			return sec, true
		}
	}
	return Section{}, false
}

// Index returns the position of id in the structure, or -1.
func (s *Song) Index(id string) int {
	for i, sec := range s.Sections {
		if sec.ID == id {
			return i
		}
	}
	return -1
}

// RoleOf returns the role for an id, using the structure. Unknown ids yield
// RoleVerse so callers always have a line budget to work with.
func (s *Song) RoleOf(id string) string {
	if sec, ok := s.Section(id); ok {
		return sec.Role
	}
	return RoleVerse
}

// Label renders a section id for humans: "prechorus2" becomes "Pre-Chorus 2".
func Label(id string) string {
	role := digitSuffix.ReplaceAllString(id, "")
	suffix := strings.TrimPrefix(id, role)
	name := strings.ToUpper(role[:1]) + role[1:]
	switch role {
	case RolePreChorus:
		name = "Pre-Chorus"
	}
	if suffix != "" {
		return name + " " + suffix
	}
	return name
}

// Label returns the human name of the section.
func (s *Song) Label(id string) string { return Label(id) }

// DefaultLines is the line budget suggested to the model for a role. It keeps
// generated sections inside a typical song shape without a second round trip.
func DefaultLines(role string) int {
	switch role {
	case RoleIntro, RoleOutro, RoleTag, RoleHook:
		return 2
	case RoleBridge:
		return 4
	case RolePreChorus:
		return 2
	default:
		return 4
	}
}

// MaxLines is the upper bound lint enforces for a role.
func MaxLines(role string) int {
	switch role {
	case RoleIntro, RoleOutro, RoleTag, RoleHook:
		return 4
	case RoleBridge:
		return 8
	default:
		return 12
	}
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".ghostwriter-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	return os.Rename(name, path)
}
