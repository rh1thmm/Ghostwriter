package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/drhythm/ghostwriter/internal/song"
)

func (a *App) newExportCmd() *cobra.Command {
	var (
		format string
		out    string
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export the song as markdown, plain text, or JSON",
		Long: `Write the finished song in structure order.

Markdown adds a title and one heading per section. Plain text uses bracketed
labels. JSON includes the metadata so another tool can pick the song up without
parsing song.json and sections/ separately.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := a.song()
			if err != nil {
				return err
			}
			lines, err := s.ReadAll()
			if err != nil {
				return err
			}
			body, err := renderExport(s, lines, format)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = fmt.Fprint(a.Out, body)
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return fmt.Errorf("create output directory: %w", err)
			}
			if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", out, err)
			}
			a.prompt(!isTTY(cmd)).Success("wrote %s (%d bytes)", out, len(body))
			return nil
		},
	}
	cmd.Flags().StringVarP(&format, "format", "f", "md", "output format: md, txt, or json")
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file (default stdout)")
	return cmd
}

// renderExport is pure so the formats can be tested without a directory.
func renderExport(s *song.Song, lines map[string][]string, format string) (string, error) {
	var b strings.Builder
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "md", "markdown":
		fmt.Fprintf(&b, "# %s\n\n", fallbackText(s.Title, "Untitled"))
		for _, sec := range s.Sections {
			fmt.Fprintf(&b, "## %s\n\n", song.Label(sec.ID))
			writeLines(&b, lines[sec.ID])
			b.WriteString("\n")
		}
	case "txt", "text", "plain":
		fmt.Fprintf(&b, "%s\n\n", fallbackText(s.Title, "Untitled"))
		for _, sec := range s.Sections {
			fmt.Fprintf(&b, "[%s]\n", song.Label(sec.ID))
			writeLines(&b, lines[sec.ID])
			b.WriteString("\n")
		}
	case "json":
		type section struct {
			ID    string   `json:"id"`
			Role  string   `json:"role"`
			Label string   `json:"label"`
			Lines []string `json:"lines"`
		}
		payload := struct {
			Title     string    `json:"title"`
			Genre     string    `json:"genre"`
			Direction string    `json:"direction"`
			Keywords  []string  `json:"keywords,omitempty"`
			Sections  []section `json:"sections"`
		}{Title: s.Title, Genre: s.Genre, Direction: s.Direction, Keywords: s.Keywords}
		for _, sec := range s.Sections {
			payload.Sections = append(payload.Sections, section{
				ID: sec.ID, Role: sec.Role, Label: song.Label(sec.ID), Lines: lines[sec.ID],
			})
		}
		data, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return "", fmt.Errorf("encode export: %w", err)
		}
		b.Write(data)
		b.WriteString("\n")
	default:
		return "", errors.New(`unknown format: use "md", "txt", or "json"`)
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// writeLines emits a section body and collapses runs of blank lines so an
// unwritten section does not produce a tall empty block.
func writeLines(b *strings.Builder, lines []string) {
	blank := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			blank++
			if blank > 1 {
				continue
			}
			b.WriteString("\n")
			continue
		}
		blank = 0
		b.WriteString(line)
		b.WriteString("\n")
	}
}

func fallbackText(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
