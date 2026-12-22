package view

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drhythm/ghostwriter/internal/song"
)

func testSong(t *testing.T) (*song.Song, map[string][]string) {
	t.Helper()
	s, err := song.New("Gravel & Dust", "folk", "leaving", nil,
		[]string{song.RoleVerse, song.RoleChorus, song.RoleVerse})
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = t.TempDir()
	if err := song.Scaffold(s, false); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSection("verse1", []string{"first <line>", "", "second & last"}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSection("chorus1", []string{"hold on"}); err != nil {
		t.Fatal(err)
	}
	all, err := s.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return s, all
}

func TestBodyRendersOnlyWrittenSectionsInOrder(t *testing.T) {
	s, all := testSong(t)
	body := Body(s, all)

	if !strings.Contains(body, "Gravel &amp; Dust") {
		t.Fatalf("title not escaped or missing:\n%s", body)
	}
	if !strings.Contains(body, "first &lt;line&gt;") {
		t.Fatalf("lyric not escaped:\n%s", body)
	}
	if !strings.Contains(body, "second &amp; last") {
		t.Fatalf("ampersand not escaped:\n%s", body)
	}
	if strings.Count(body, "<section>") != 2 {
		t.Fatalf("empty section should be omitted:\n%s", body)
	}
	if strings.Index(body, "Verse 1") > strings.Index(body, "Chorus 1") {
		t.Fatalf("sections out of order:\n%s", body)
	}
	if strings.Contains(body, "Verse 2") {
		t.Fatalf("unwritten section rendered:\n%s", body)
	}
}

func TestPageHasNoChrome(t *testing.T) {
	s, all := testSong(t)
	page := Page(s, all)
	for _, unwanted := range []string{"ghostwriter", "<nav", "<button", "<header", "<footer", "genre", "direction"} {
		if strings.Contains(strings.ToLower(page), unwanted) {
			t.Fatalf("page contains UI chrome %q:\n%s", unwanted, page)
		}
	}
	if !strings.Contains(page, "<title>Gravel &amp; Dust</title>") {
		t.Fatal("document title missing")
	}
}

func TestTagChangesWithContent(t *testing.T) {
	s, all := testSong(t)
	a := Tag(Body(s, all))
	b := Tag(Body(s, all))
	if a != b {
		t.Fatal("identical content should produce an identical tag")
	}
	all["chorus1"] = []string{"different"}
	if Tag(Body(s, all)) == a {
		t.Fatal("changed content must change the tag")
	}
}

func TestHandlerServesPageAndRefresh(t *testing.T) {
	s, _ := testSong(t)
	h := Handler(s.Dir)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "first &lt;line&gt;") {
		t.Fatalf("page body missing lyrics:\n%s", rec.Body.String())
	}

	refresh := httptest.NewRecorder()
	h.ServeHTTP(refresh, httptest.NewRequest(http.MethodGet, "/content", nil))
	if refresh.Header().Get("ETag") == "" {
		t.Fatal("refresh response has no ETag")
	}

	if err := s.WriteSection("verse2", []string{"a new verse"}); err != nil {
		t.Fatal(err)
	}
	after := httptest.NewRecorder()
	h.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/content", nil))
	if after.Header().Get("ETag") == refresh.Header().Get("ETag") {
		t.Fatal("ETag did not change after an edit on disk")
	}
	if !strings.Contains(after.Body.String(), "a new verse") {
		t.Fatal("edit was not picked up")
	}
}

func TestHandlerReportsMissingSong(t *testing.T) {
	dir := t.TempDir()
	rec := httptest.NewRecorder()
	Handler(dir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ghostwriter init") {
		t.Fatalf("error should name the fix: %s", rec.Body.String())
	}
}

func TestHandlerRejectsUnknownPaths(t *testing.T) {
	s, _ := testSong(t)
	rec := httptest.NewRecorder()
	Handler(s.Dir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestHandlerToleratesMissingSectionFile(t *testing.T) {
	s, _ := testSong(t)
	if err := os.Remove(filepath.Join(s.Dir, song.SectionsDir, "chorus1.txt")); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	Handler(s.Dir).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
}
