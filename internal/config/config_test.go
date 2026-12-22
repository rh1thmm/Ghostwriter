package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultIsUsableOnceKeyIsSet(t *testing.T) {
	cfg := Default()
	cfg.APIKey = "test"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default config should validate with a key: %v", err)
	}
	if cfg.Model(TierDraft).Reasoning {
		t.Fatal("draft tier should not pay for reasoning tokens by default")
	}
}

func TestValidateRejectsMissingBudgetFields(t *testing.T) {
	cases := map[string]func(*Config){
		"empty base_url":       func(c *Config) { c.BaseURL = "" },
		"missing key":          func(c *Config) { c.APIKey = "" },
		"zero tokens":          func(c *Config) { c.MaxTokensPerCall = 0 },
		"negative cap":         func(c *Config) { c.MaxCostTotalUSD = -1 },
		"zero timeout":         func(c *Config) { c.RequestTimeout = 0 },
		"missing draft model":  func(c *Config) { c.SetModel(TierDraft, Model{InputPricePer1MUSD: 1}) },
		"negative draft price": func(c *Config) { c.SetModel(TierDraft, Model{ID: "x", OutputPricePer1MUSD: -1}) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			cfg.APIKey = "test"
			mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestLoadFileAppliesValuesAndEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	body := strings.Join([]string{
		"# comment",
		"base_url = https://example.test/v1/ ",
		"api_key='secret'",
		"draft_model=custom/draft",
		"draft_input_per_1m_usd=0.5",
		"router_enabled=false",
		"bogus_key=1",
		"not a pair",
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GHOSTWRITER_MODEL_OVERRIDE", "")
	t.Setenv("GHOSTWRITER_MAX_TOKENS_PER_CALL", "77")
	t.Setenv("GHOSTWRITER_DRAFT_MODEL", "env/draft")

	cfg, warnings, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if cfg.BaseURL != "https://example.test/v1" {
		t.Fatalf("base_url = %q", cfg.BaseURL)
	}
	if cfg.APIKey != "secret" {
		t.Fatalf("api_key = %q", cfg.APIKey)
	}
	if cfg.Model(TierDraft).ID != "env/draft" {
		t.Fatalf("env should win over the file, got %q", cfg.Model(TierDraft).ID)
	}
	if cfg.Model(TierDraft).InputPricePer1MUSD != 0.5 {
		t.Fatalf("price = %v", cfg.Model(TierDraft).InputPricePer1MUSD)
	}
	if cfg.MaxTokensPerCall != 77 {
		t.Fatalf("max tokens = %d", cfg.MaxTokensPerCall)
	}
	if cfg.RouterEnabled {
		t.Fatal("router_enabled=false should disable routing")
	}
	if len(warnings) < 2 {
		t.Fatalf("expected warnings for the unknown key and the broken line, got %v", warnings)
	}
}

func TestLoadFileMissingReturnsDefaults(t *testing.T) {
	cfg, warnings, err := LoadFile(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatalf("missing file should not fail: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if cfg.Model(TierPremium).ID != Default().Model(TierPremium).ID {
		t.Fatal("expected defaults for a missing file")
	}
}

func TestSetKeyPatchesWithoutReformatting(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	original := "# keep me\napi_key=old\nfuture_key=untouched\ntemperature=0.8\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(path, "api_key", "new"); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(path, "max_cost_total_usd", "1.25"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"# keep me", "api_key=new", "future_key=untouched", "temperature=0.8", "max_cost_total_usd=1.25"} {
		if !strings.Contains(got, want) {
			t.Fatalf("patched file missing %q:\n%s", want, got)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != FileMode {
		t.Fatalf("mode = %v, want %v", info.Mode().Perm(), os.FileMode(FileMode))
	}
}

func TestSetKeyRejectsBadInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := SetKey(path, "unknown_key", "1"); err == nil {
		t.Fatal("expected an error for an unknown key")
	}
	if err := SetKey(path, "max_tokens_per_call", "not-a-number"); err == nil {
		t.Fatal("expected an error for an unparsable value")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a rejected write must not create the file")
	}
}

func TestEnsureFileDoesNotOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte("api_key=mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	created, err := EnsureFile(path, Default())
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("EnsureFile reported a creation for an existing file")
	}
	data, _ := os.ReadFile(path)
	if string(data) != "api_key=mine\n" {
		t.Fatalf("contents changed: %q", data)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != FileMode {
		t.Fatalf("existing file permissions were not repaired: %v", info.Mode().Perm())
	}
}

func TestRenderRoundTrips(t *testing.T) {
	cfg := Default()
	cfg.APIKey = "round-trip"
	cfg.RequestTimeout = 45 * time.Second
	cfg.SetModel(TierDraft, Model{ID: "draft/x", InputPricePer1MUSD: 0.07, OutputPricePer1MUSD: 0.11, Reasoning: true})

	path := filepath.Join(t.TempDir(), FileName)
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	got, warnings, err := LoadFile(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("rendered file produced warnings: %v", warnings)
	}
	if got.Model(TierDraft) != cfg.Model(TierDraft) {
		t.Fatalf("draft model round trip: %+v != %+v", got.Model(TierDraft), cfg.Model(TierDraft))
	}
	if got.RequestTimeout != 45*time.Second {
		t.Fatalf("timeout = %v", got.RequestTimeout)
	}
	if got.APIKey != "round-trip" {
		t.Fatalf("api key = %q", got.APIKey)
	}
}

func TestParseTierAliases(t *testing.T) {
	cases := map[string]Tier{"auto": TierAuto, "cheap": TierDraft, "best": TierPremium, "PREMIUM": TierPremium}
	for in, want := range cases {
		got, err := ParseTier(in)
		if err != nil || got != want {
			t.Fatalf("ParseTier(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseTier("gold"); err == nil {
		t.Fatal("expected an error for an unknown tier")
	}
}
