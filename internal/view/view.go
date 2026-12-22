// Package view renders a song as a bare HTML page for local reading.
//
// The page is deliberately unadorned: no navigation, no metadata, no controls.
// It contains the song title, one heading per written section, and the lyric
// lines. A few lines of inline script poll for changes so the page follows an
// edit on disk without a manual reload; nothing else is visible.
package view

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"strings"

	"github.com/drhythm/ghostwriter/internal/song"
)

// PageTitle is used when the song has no title.
const PageTitle = "Untitled"

// Body renders the song body: title, section headings, and lyrics. Empty
// sections are omitted. Every value is HTML-escaped; lyric lines keep their
// text exactly, including internal spacing.
func Body(s *song.Song, lines map[string][]string) string {
	var b strings.Builder
	b.WriteString(`<h1>`)
	b.WriteString(html.EscapeString(fallback(s.Title, PageTitle)))
	b.WriteString("</h1>\n")
	for _, sec := range s.Sections {
		lyrics := trimBlank(lines[sec.ID])
		if len(lyrics) == 0 {
			continue
		}
		b.WriteString(`<section><h2>`)
		b.WriteString(html.EscapeString(song.Label(sec.ID)))
		b.WriteString("</h2>\n")
		for _, line := range lyrics {
			line = strings.TrimRight(line, " \t")
			if line == "" {
				b.WriteString("<div class=gap></div>\n")
				continue
			}
			b.WriteString("<p>")
			b.WriteString(html.EscapeString(line))
			b.WriteString("</p>\n")
		}
		b.WriteString("</section>\n")
	}
	return b.String()
}

// Page wraps Body in a minimal document.
func Page(s *song.Song, lines map[string][]string) string {
	return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + html.EscapeString(fallback(s.Title, PageTitle)) + `</title>
<style>
:root { color-scheme: light dark; }
body {
  margin: 0;
  padding: 5rem 1.5rem 7rem;
  background: #fff;
  color: #1a1a1a;
  font: 17px/1.7 ui-serif, Georgia, "Times New Roman", serif;
}
main { max-width: 30rem; margin: 0 auto; }
h1 {
  margin: 0 0 3.5rem;
  font-size: .72rem;
  font-weight: 400;
  letter-spacing: .22em;
  text-transform: uppercase;
  color: #8a8a8a;
}
h2 {
  margin: 2.6rem 0 .95rem;
  font-size: .64rem;
  font-weight: 400;
  letter-spacing: .2em;
  text-transform: uppercase;
  color: #9a9a9a;
}
p { margin: 0 0 .3rem; white-space: pre-wrap; }
.gap { height: .9rem; }
@media (prefers-color-scheme: dark) {
  body { background: #121212; color: #ececec; }
  h1, h2 { color: #757575; }
}
</style>
</head>
<body>
<main id="song">
` + Body(s, lines) + `</main>
<script>
let seen = "";
async function poll() {
  const res = await fetch("/content", { cache: "no-store" });
  const tag = res.headers.get("ETag") || "";
  if (tag !== seen) {
    seen = tag;
    document.getElementById("song").innerHTML = await res.text();
    const title = document.querySelector("#song h1");
    if (title) document.title = title.textContent;
  }
}
setInterval(poll, 1500);
</script>
</body>
</html>
`
}

// Tag identifies a body so the reader can tell whether the file changed.
func Tag(body string) string {
	sum := sha256.Sum256([]byte(body))
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

// Handler serves the page and its refresh endpoint. It re-reads the song on
// every request, so editing a section updates the open page without restarting
// the server.
func Handler(dir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/content", func(w http.ResponseWriter, _ *http.Request) {
		s, lines, err := load(dir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		body := Body(s, lines)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("ETag", Tag(body))
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		s, lines, err := load(dir)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, Page(s, lines))
	})
	return mux
}

func load(dir string) (*song.Song, map[string][]string, error) {
	s, err := song.Load(dir)
	if err != nil {
		return nil, nil, err
	}
	lines, err := s.ReadAll()
	if err != nil {
		return nil, nil, err
	}
	return s, lines, nil
}

// trimBlank drops leading and trailing blank lines so spacing around a section
// is owned by the layout, not by stray newlines in the file.
func trimBlank(lines []string) []string {
	start, end := 0, len(lines)
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

func fallback(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
