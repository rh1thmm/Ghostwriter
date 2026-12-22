// Package ui provides the small set of ANSI-styled prompts ghostwriter needs.
//
// It intentionally stops short of a full terminal UI: onboarding is a handful
// of labelled questions, not a screen. Keeping the prompts non-curses means the
// binary stays trivially pipeable, works over SSH, and can run non-interactively
// in CI, where every prompt falls back to a supplied default.
package ui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// ANSI escape sequences. They are emitted only when colour is enabled for the
// stream, so redirected output stays clean.
const (
	escReset  = "\x1b[0m"
	escBold   = "\x1b[1m"
	escDim    = "\x1b[2m"
	escAccent = "\x1b[38;5;111m"
	escWarn   = "\x1b[38;5;179m"
	escError  = "\x1b[38;5;203m"
	escOK     = "\x1b[38;5;114m"
)

// Exported style names for callers that need to decorate their own output with
// the same palette.
const (
	Bold   = escBold
	Dim    = escDim
	Accent = escAccent
	Good   = escOK
	Bad    = escError
	Warn   = escWarn
)

// Prompter reads answers from an input stream and writes questions to an output
// stream. Construct it with New or NewNonInteractive; the zero value is invalid.
type Prompter struct {
	in      *bufio.Reader
	out     io.Writer
	color   bool
	nonIntv bool
}

// New returns a Prompter bound to stdin and stdout. Colour is enabled only when
// stdout is a terminal, which is also when interactive defaults are honoured.
func New() *Prompter {
	return &Prompter{
		in:      bufio.NewReader(os.Stdin),
		out:     os.Stdout,
		color:   isTerminal(os.Stdout),
		nonIntv: !isTerminal(os.Stdin),
	}
}

// NewNonInteractive returns a Prompter that answers every question with the
// caller-supplied default. `ghostwriter init --no-input` and `--dry-run`
// pipelines use it.
func NewNonInteractive(out io.Writer) *Prompter {
	return &Prompter{in: bufio.NewReader(strings.NewReader("")), out: out, nonIntv: true}
}

// Out returns the stream prompts and decorations are written to.
func (p *Prompter) Out() io.Writer { return p.out }

// Style applies an ANSI style when colour is enabled for the stream.
func (p *Prompter) Style(code, s string) string { return p.style(code, s) }

// SetOut redirects prompts to another stream. Commands call it so that tests
// and `--quiet` output stay on the writer they were given.
func (p *Prompter) SetOut(w io.Writer) { p.out = w }

// Interactive reports whether questions will actually be asked.
func (p *Prompter) Interactive() bool { return !p.nonIntv }

func (p *Prompter) style(code, s string) string {
	if !p.color {
		return s
	}
	return code + s + escReset
}

// Header prints a bold section title, used to separate onboarding stages.
func (p *Prompter) Header(title string) {
	fmt.Fprintln(p.out, p.style(escBold+escAccent, title))
}

// Info prints a dimmed explanatory line.
func (p *Prompter) Info(format string, args ...any) {
	fmt.Fprintln(p.out, p.style(escDim, fmt.Sprintf(format, args...)))
}

// Success prints a confirmation line in green.
func (p *Prompter) Success(format string, args ...any) {
	fmt.Fprintln(p.out, p.style(escOK, fmt.Sprintf(format, args...)))
}

// Warn prints a caution line in amber.
func (p *Prompter) Warn(format string, args ...any) {
	fmt.Fprintln(p.out, p.style(escWarn, fmt.Sprintf(format, args...)))
}

// Error prints a failure line in red.
func (p *Prompter) Error(format string, args ...any) {
	fmt.Fprintln(p.out, p.style(escError, fmt.Sprintf(format, args...)))
}

// Text asks a free-form question. An empty answer (or a non-interactive run)
// yields def. The prompt shows def in brackets so the skip path is obvious.
func (p *Prompter) Text(label, def string) (string, error) {
	shown := label
	if def != "" {
		shown = fmt.Sprintf("%s [%s]", label, def)
	}
	fmt.Fprintf(p.out, "%s %s ", p.style(escAccent, "?"), shown)
	if p.nonIntv {
		fmt.Fprintln(p.out, p.style(escDim, def))
		return def, nil
	}
	line, err := p.readLine()
	if err != nil {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return def, nil
	}
	return line, nil
}

// Confirm asks a yes/no question. Enter accepts def; anything else must start
// with y or n, and a non-interactive run always takes def.
func (p *Prompter) Confirm(label string, def bool) (bool, error) {
	hint := "y/N"
	if def {
		hint = "Y/n"
	}
	fmt.Fprintf(p.out, "%s %s [%s] ", p.style(escAccent, "?"), label, hint)
	if p.nonIntv {
		fmt.Fprintln(p.out, p.style(escDim, strconv.FormatBool(def)))
		return def, nil
	}
	line, err := p.readLine()
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "":
		return def, nil
	case "y", "yes":
		return true, nil
	case "n", "no":
		return false, nil
	default:
		return def, nil
	}
}

// OptionalText asks a question whose empty answer is allowed and meaningful.
// It differs from Text only in that no default is echoed.
func (p *Prompter) OptionalText(label string) (string, error) {
	fmt.Fprintf(p.out, "%s %s ", p.style(escAccent, "?"), label)
	if p.nonIntv {
		fmt.Fprintln(p.out)
		return "", nil
	}
	line, err := p.readLine()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// Choice asks the user to pick one of options by number. Enter selects def,
// which must be within range. Non-interactive runs return def.
func (p *Prompter) Choice(label string, options []string, def int) (int, error) {
	if len(options) == 0 {
		return 0, errors.New("ui: choice needs at least one option")
	}
	if def < 0 || def >= len(options) {
		return 0, fmt.Errorf("ui: default index %d out of range", def)
	}
	fmt.Fprintf(p.out, "%s %s\n", p.style(escAccent, "?"), label)
	for i, opt := range options {
		marker := " "
		if i == def {
			marker = ">"
		}
		fmt.Fprintf(p.out, "  %s %s %s\n", marker, p.style(escDim, strconv.Itoa(i+1)+")"), opt)
	}
	fmt.Fprintf(p.out, "  %s ", p.style(escDim, fmt.Sprintf("choose 1-%d [%d]", len(options), def+1)))
	if p.nonIntv {
		fmt.Fprintln(p.out, p.style(escDim, strconv.Itoa(def+1)))
		return def, nil
	}
	line, err := p.readLine()
	if err != nil {
		return 0, err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return def, nil
	}
	n, err := strconv.Atoi(line)
	if err != nil || n < 1 || n > len(options) {
		return def, nil
	}
	return n - 1, nil
}

// isTerminal reports whether f is attached to a character device. The check
// avoids a dependency on x/term and is accurate for the redirect and pipe cases
// the CLI cares about.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// readLine reads one line and tolerates a bare EOF after partial input so that
// a Ctrl-D at a prompt behaves like accepting the default.
func (p *Prompter) readLine() (string, error) {
	line, err := p.in.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) && line != "" {
			return line, nil
		}
		return "", err
	}
	return line, nil
}
