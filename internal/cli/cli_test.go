package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/drhythm/ghostwriter/internal/config"
	"github.com/drhythm/ghostwriter/internal/song"
)

type fakeProvider struct {
	calls     atomic.Int64
	routerHit atomic.Int64
	lastBody  atomic.Value
}

// newFakeProvider emulates an OpenAI-compatible endpoint. The drafting models
// return the number of lines the prompt's selection asks for, so tweak can be
// exercised end to end.
func newFakeProvider(t *testing.T) (*fakeProvider, *httptest.Server) {
	t.Helper()
	fp := &fakeProvider{}
	selection := regexp.MustCompile(`\((\d+) lines total\)`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp.calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		fp.lastBody.Store(string(raw))
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)

		var content string
		if strings.Contains(req.Model, "gpt-oss") {
			fp.routerHit.Add(1)
			content = `{"tier":"draft","why":"verse work"}`
		} else {
			text := ""
			if len(req.Messages) > 0 {
				text = req.Messages[len(req.Messages)-1].Content
			}
			if m := selection.FindStringSubmatch(text); m != nil {
				n := m[1]
				lines := `["replacement one","replacement two","replacement three"]`
				if n == "1" {
					lines = `["replacement one"]`
				} else if n == "2" {
					lines = `["replacement one","replacement two"]`
				}
				content = `{"summary":"revised chorus","lines":` + lines + `}`
			} else {
				content = `{"summary":"Packing up and leaving before dawn.","lines":["Gravel keeps the shape of every tire","The river takes the long way out","I packed the porch light in a jar","And left the rest to figure out"]}`
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"model": req.Model,
			"choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"},
			},
			"usage": map[string]any{"prompt_tokens": 200, "completion_tokens": 40, "total_cost": 0.000012},
		})
		w.Header().Set("Content-Type", "application/json")
		w.Write(payload)
	}))
	return fp, srv
}

// testEnvironment writes a configuration that points at the fake provider and
// returns a runnable root command with captured output.
func testEnvironment(t *testing.T, baseURL string) (*App, *bytes.Buffer, string) {
	t.Helper()
	home := t.TempDir()
	cfgPath := filepath.Join(home, config.FileName)
	t.Setenv("HOME", home)
	t.Setenv("GHOSTWRITER_CONFIG", cfgPath)
	t.Setenv("OPENROUTER_API_KEY", "")

	cfg := config.Default()
	cfg.BaseURL = baseURL
	cfg.APIKey = "test-key"
	cfg.MaxCostPerCallUSD = 1
	cfg.MaxCostTotalUSD = 10
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	app := &App{Out: &out, Err: &out}
	root := app.newRoot()
	root.SetOut(&out)
	root.SetErr(&out)
	return app, &out, cfgPath
}

func run(app *App, args ...string) error {
	root := app.newRoot()
	root.SetOut(app.Out)
	root.SetErr(app.Out)
	root.SetArgs(args)
	return root.Execute()
}

func TestInitDraftTweakExportFlow(t *testing.T) {
	fp, srv := newFakeProvider(t)
	defer srv.Close()
	app, out, cfgPath := testEnvironment(t, srv.URL)

	songDir := filepath.Join(t.TempDir(), "song")
	if err := run(app, "init", songDir, "--no-input", "--title", "Gravel Road",
		"--genre", "indie folk", "--direction", "leaving town",
		"--keywords", "gravel", "--structure", "verse-chorus-bridge"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(songDir, song.MetaFile)); err != nil {
		t.Fatalf("song.json missing: %v", err)
	}

	// A dry run must not spend anything.
	before := fp.calls.Load()
	if err := run(app, "draft", "--dir", songDir, "--dry-run"); err != nil {
		t.Fatalf("dry-run: %v\n%s", err, out)
	}
	if fp.calls.Load() != before {
		t.Fatal("--dry-run sent a request")
	}
	if !strings.Contains(out.String(), "worst-case cost") {
		t.Fatalf("dry run did not print a cost estimate:\n%s", out)
	}

	// Draft one section explicitly: the router picks the tier, then the draft runs.
	if err := run(app, "draft", "verse1", "--dir", songDir); err != nil {
		t.Fatalf("draft verse1: %v\n%s", err, out)
	}
	if fp.routerHit.Load() == 0 {
		t.Fatal("router model was not called")
	}

	// A batch draft writes the remaining sections and reuses repeated choruses
	// instead of paying for them.
	callsBeforeBatch := fp.calls.Load()
	if err := run(app, "draft", "--dir", songDir); err != nil {
		t.Fatalf("batch draft: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "reused chorus1") {
		t.Fatalf("repeated chorus was not reused:\n%s", out)
	}
	batchCalls := fp.calls.Load() - callsBeforeBatch

	// Line-targeted tweak keeps the line count and records a diff.
	if err := run(app, "tweak", "chorus1", "--dir", songDir, "--lines", "2", "-i", "meaner"); err != nil {
		t.Fatalf("tweak: %v\n%s", err, out)
	}
	s, err := song.Load(songDir)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := s.ReadSection("chorus1")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 4 {
		t.Fatalf("tweak changed the line count: %v", lines)
	}
	if lines[1] != "replacement one" {
		t.Fatalf("tweak did not replace line 2: %v", lines)
	}

	// Ledger: every paid call is recorded, spend is positive, no error events.
	events, err := song.ReadEvents(songDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || song.Spend(events) <= 0 {
		t.Fatalf("ledger has no spend: %+v", events)
	}
	for _, e := range events {
		if e.Status == song.StatusError {
			t.Fatalf("unexpected error event: %+v", e)
		}
	}
	if batchCalls == 0 {
		t.Fatal("batch draft made no calls")
	}

	// Export JSON and read it back.
	exportPath := filepath.Join(t.TempDir(), "out.json")
	if err := run(app, "export", "--dir", songDir, "--format", "json", "-o", exportPath); err != nil {
		t.Fatalf("export: %v\n%s", err, out)
	}
	var exported struct {
		Title    string `json:"title"`
		Sections []struct {
			ID    string   `json:"id"`
			Lines []string `json:"lines"`
		} `json:"sections"`
	}
	data, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatalf("exported json: %v", err)
	}
	if exported.Title != "Gravel Road" || len(exported.Sections) != 6 {
		t.Fatalf("exported song = %+v", exported)
	}

	// Lint passes after a clean flow.
	if err := run(app, "lint", "--dir", songDir); err != nil {
		t.Fatalf("lint: %v\n%s", err, out)
	}

	// The config file still holds the key the test wrote.
	cfg, _, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "test-key" {
		t.Fatalf("api key was clobbered: %q", cfg.APIKey)
	}
}

func TestFreshDraftOmitsPreviousVersionAndUsesTemperature(t *testing.T) {
	fp, srv := newFakeProvider(t)
	defer srv.Close()
	app, out, _ := testEnvironment(t, srv.URL)
	songDir := filepath.Join(t.TempDir(), "song")
	if err := run(app, "init", songDir, "--no-input", "--structure", "verse"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if err := run(app, "draft", "verse1", "--dir", songDir, "--no-router"); err != nil {
		t.Fatalf("first draft: %v\n%s", err, out)
	}

	out.Reset()
	if err := run(app, "draft", "verse1", "--dir", songDir, "--fresh", "--no-router",
		"--temperature", "1.2", "-i", "new angle"); err != nil {
		t.Fatalf("fresh draft: %v\n%s", err, out)
	}
	body, _ := fp.lastBody.Load().(string)
	if strings.Contains(body, "Gravel keeps the shape of every tire") {
		t.Fatalf("--fresh still sent the previous version:\n%s", body)
	}
	if !strings.Contains(body, `"temperature":1.2`) {
		t.Fatalf("temperature override missing from the request:\n%s", body)
	}
	if !strings.Contains(body, "NEW TAKE") {
		t.Fatalf("fresh marker missing from the prompt:\n%s", body)
	}

	// A redraft that returns identical lines warns instead of pretending to work.
	out.Reset()
	if err := run(app, "draft", "verse1", "--dir", songDir, "--no-router"); err != nil {
		t.Fatalf("redraft: %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "unchanged") {
		t.Fatalf("identical redraft was not reported:\n%s", out)
	}
}

func TestOverlapRatio(t *testing.T) {
	before := []string{"one", "two", "three", "four"}
	if got := overlapRatio(before, before); got != 1 {
		t.Fatalf("identical = %v", got)
	}
	if got := overlapRatio(before, []string{"one", "new", "newer", "newest"}); got != 0.25 {
		t.Fatalf("quarter = %v", got)
	}
	if got := overlapRatio(nil, before); got != 0 {
		t.Fatalf("empty before = %v", got)
	}
	if got := overlapRatio(before, []string{"ONE", " two "}); got != 0.5 {
		t.Fatalf("case/space insensitive = %v", got)
	}
}

func TestBudgetCapRefusesRequest(t *testing.T) {
	fp, srv := newFakeProvider(t)
	defer srv.Close()
	app, out, _ := testEnvironment(t, srv.URL)
	songDir := filepath.Join(t.TempDir(), "song")
	if err := run(app, "init", songDir, "--no-input", "--structure", "verse-chorus"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}

	t.Setenv("GHOSTWRITER_MAX_COST_TOTAL_USD", "0.0000001")
	before := fp.calls.Load()
	err := run(app, "draft", "--dir", songDir, "--no-router")
	if err == nil {
		t.Fatal("expected the total cap to refuse the request")
	}
	if !strings.Contains(err.Error(), "max_cost_total_usd") {
		t.Fatalf("unexpected error: %v", err)
	}
	if fp.calls.Load() != before {
		t.Fatal("a refused request still reached the provider")
	}
}

func TestLintExitCodeForBrokenSong(t *testing.T) {
	app, out, _ := testEnvironment(t, "http://127.0.0.1:1/v1")
	songDir := filepath.Join(t.TempDir(), "song")
	if err := run(app, "init", songDir, "--no-input", "--structure", "verse"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	// Removing a section file is an error, so lint must exit 1.
	if err := os.Remove(filepath.Join(songDir, song.SectionsDir, "verse1.txt")); err != nil {
		t.Fatal(err)
	}
	err := run(app, "lint", "--dir", songDir)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 1 {
		t.Fatalf("lint error = %v, want ExitError 1", err)
	}
}

func TestConfigSetAndModelSet(t *testing.T) {
	app, out, cfgPath := testEnvironment(t, "http://127.0.0.1:1/v1")
	if err := run(app, "config", "set", "max_cost_total_usd", "0.75"); err != nil {
		t.Fatalf("config set: %v\n%s", err, out)
	}
	if err := run(app, "model", "set", "premium", "vendor/model-x", "--input-price", "2", "--output-price", "8"); err != nil {
		t.Fatalf("model set: %v\n%s", err, out)
	}
	cfg, _, err := config.LoadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxCostTotalUSD != 0.75 {
		t.Fatalf("max total = %v", cfg.MaxCostTotalUSD)
	}
	m := cfg.Model(config.TierPremium)
	if m.ID != "vendor/model-x" || m.InputPricePer1MUSD != 2 || m.OutputPricePer1MUSD != 8 {
		t.Fatalf("premium tier = %+v", m)
	}
	if err := run(app, "config", "set", "nonsense_key", "1"); err == nil {
		t.Fatal("unknown keys must be rejected")
	}
}

func TestInterruptedTweakKeepsFileStable(t *testing.T) {
	// A tweak that returns the wrong line count must leave the section intact.
	dir := t.TempDir()
	s, err := song.New("t", "g", "d", nil, []string{song.RoleChorus})
	if err != nil {
		t.Fatal(err)
	}
	s.Dir = dir
	if err := song.Scaffold(s, false); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSection("chorus1", []string{"one", "two"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, song.SectionsDir, "chorus1.txt"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"{\"lines\":[\"a\",\"b\",\"c\",\"d\"]}"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer srv.Close()
	app, _, _ := testEnvironment(t, srv.URL)
	err = run(app, "tweak", "chorus1", "--dir", dir, "--lines", "1", "-i", "sharper", "--no-router")
	if err == nil {
		t.Fatal("expected the line-count mismatch to be rejected")
	}
	after, _ := os.ReadFile(filepath.Join(dir, song.SectionsDir, "chorus1.txt"))
	if !bytes.Equal(before, after) {
		t.Fatal("a rejected tweak modified the section")
	}
}
