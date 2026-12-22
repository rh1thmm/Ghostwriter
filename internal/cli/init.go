package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/song"
	"github.com/drhythm/ghostwriter/internal/ui"
)

// newInitCmd builds `ghostwriter init`. Init is free: it may write local files
// and the configuration template, but it never contacts a provider, so the
// onboarding prompt can be run as often as needed.
func (a *App) newInitCmd() *cobra.Command {
	var (
		title     string
		genre     string
		direction string
		keywords  string
		structure string
		noInput   bool
		force     bool
	)
	cmd := &cobra.Command{
		Use:   "init [directory]",
		Short: "Create a song directory and the onboarding metadata",
		Long: `Create song.json, sections/, summaries.json, and events.jsonl.

An optional onboarding prompt collects the title, genre, direction, keywords,
and structure. Skip it with --no-input and pass the same values as flags, which
is what CI and scripted setups use. Existing lyric files are never overwritten;
--force only permits running inside a directory that already has files.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				a.Dir = args[0]
			}
			return a.runInit(cmd, initOptions{
				title: title, genre: genre, direction: direction,
				keywords: keywords, structure: structure,
				noInput: noInput, force: force,
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&title, "title", "", "song title")
	f.StringVar(&genre, "genre", "", "genre or stylistic lane")
	f.StringVar(&direction, "direction", "", "narrative direction or emotional target")
	f.StringVar(&keywords, "keywords", "", "comma-separated images or themes to keep present")
	f.StringVar(&structure, "structure", "", "preset name or role list, e.g. \"verse chorus verse chorus\"")
	f.BoolVar(&noInput, "no-input", false, "skip onboarding and use flags/defaults")
	f.BoolVar(&force, "force", false, "write the song files even if the directory is not empty")
	return cmd
}

type initOptions struct {
	title     string
	genre     string
	direction string
	keywords  string
	structure string
	noInput   bool
	force     bool
}

func (a *App) runInit(cmd *cobra.Command, opt initOptions) error {
	p := a.prompt(opt.noInput || !isTTY(cmd))
	abs, err := filepath.Abs(a.Dir)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", a.Dir, err)
	}
	a.Dir = abs

	// Create the configuration before anything else so the user has somewhere
	// to put their key even if they stop after onboarding.
	created, err := config.EnsureFile(a.ConfigPath, config.Default())
	if err != nil {
		return err
	}
	if created {
		p.Success("created %s (chmod 600)", a.ConfigPath)
		p.Info("add your OpenRouter key there or export OPENROUTER_API_KEY")
	}

	p.Header("ghostwriter init")
	p.Info("directory: %s", abs)
	p.Info("configuration: %s", a.ConfigPath)
	p.Info("press Enter to accept each default; --no-input skips all questions")

	voice := a.Cfg.Model(config.TierDraft)
	p.Info("drafting with %s, escalating to %s for hooks and polish",
		voice.ID, a.Cfg.Model(config.TierPremium).ID)
	fmt.Fprintln(a.Out)

	if opt.title == "" && !opt.noInput {
		opt.title, err = p.Text("Title", defaultTitle(abs))
		if err != nil {
			return err
		}
	}
	if opt.title == "" {
		opt.title = defaultTitle(abs)
	}

	if opt.genre == "" && !opt.noInput {
		opt.genre, err = p.Text("Genre", "pop")
		if err != nil {
			return err
		}
	}

	if opt.direction == "" && !opt.noInput {
		opt.direction, err = p.Text("Direction", "quiet resolve after a long night")
		if err != nil {
			return err
		}
	}

	if opt.keywords == "" && !opt.noInput {
		opt.keywords, err = p.OptionalText("Keywords (comma-separated, Enter to skip):")
		if err != nil {
			return err
		}
	}

	roles, err := a.resolveStructure(p, opt)
	if err != nil {
		return err
	}

	s, err := song.New(opt.title, opt.genre, opt.direction, splitKeywords(opt.keywords), roles)
	if err != nil {
		return err
	}
	s.Dir = abs
	if err := song.Scaffold(s, opt.force); err != nil {
		return err
	}

	p.Success("created %s", filepath.Join(abs, song.MetaFile))
	for _, sec := range s.Sections {
		p.Info("  %s/%s.txt  (%s, %d lines)", song.SectionsDir, sec.ID, sec.Role, song.DefaultLines(sec.Role))
	}
	p.Info("  %s, %s", song.SummariesFile, song.EventsFile)
	fmt.Fprintln(a.Out)

	// A CHORUS with no genre anchor is the most common onboarding regret, so
	// remind rather than block: the song is still draftable.
	if strings.TrimSpace(opt.genre) == "" {
		p.Warn("no genre set; drafts will have no stylistic anchor (edit song.json)")
	}

	p.Header("next")
	p.Info("ghostwriter draft --dry-run      # inspect the prompt and cost, send nothing")
	p.Info("ghostwriter draft                # write every empty section")
	p.Info("ghostwriter tweak chorus1 --lines 2 --instruction \"make it meaner\"")
	p.Info("ghostwriter lint                 # free checks before spending")
	p.Info("ghostwriter export -o song.md")
	return nil
}

// resolveStructure uses the flag, the preset list, or a free-form role list,
// in that order.
func (a *App) resolveStructure(p *ui.Prompter, opt initOptions) ([]string, error) {
	if opt.structure != "" {
		if roles, err := song.PresetStructure(opt.structure); err == nil {
			return roles, nil
		}
		roles, err := song.ParseStructure(opt.structure)
		if err != nil {
			return nil, fmt.Errorf("structure %q: %w", opt.structure, err)
		}
		return roles, nil
	}
	if opt.noInput {
		return song.PresetStructure(song.Presets[0].Name)
	}

	names := make([]string, len(song.Presets))
	for i, preset := range song.Presets {
		names[i] = fmt.Sprintf("%-22s %s", preset.Name, strings.Join(preset.Sections, " "))
	}
	idx, err := p.Choice("Structure", names, 1)
	if err != nil {
		return nil, err
	}
	return song.PresetStructure(song.Presets[idx].Name)
}

// defaultTitle derives a usable title from the directory name so that the
// prompt has a sensible default instead of forcing the user to type one.
func defaultTitle(dir string) string {
	base := filepath.Base(dir)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return "untitled"
	}
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.ReplaceAll(base, "_", " ")
	words := strings.Fields(base)
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

func splitKeywords(s string) []string {
	var out []string
	for _, kw := range strings.Split(s, ",") {
		kw = strings.TrimSpace(kw)
		if kw != "" {
			out = append(out, kw)
		}
	}
	return out
}

// isTTY reports whether the command's output is a terminal. Onboarding is
// skipped when it is not, which keeps `ghostwriter init | tee log` honest.
func isTTY(cmd *cobra.Command) bool {
	out := cmd.OutOrStdout()
	f, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
