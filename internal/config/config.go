// Package config loads and stores the ghostwriter credential, model-routing, and
// budget configuration that lives in ~/.ghostwriterconf.
//
// The file is a flat key=value list rather than JSON or TOML so that the
// install, update, and uninstall shell scripts can read and edit it with grep
// and sed without pulling in a parser. Values resolve in this order, each step
// overriding the previous one:
//
//	defaults < file < GHOSTWRITER_* environment variables < CLI flags
//
// Every budget key is a hard cap. The CLI refuses to send a request whose
// worst-case cost would cross a cap, so a typo in a price or a runaway prompt
// can never silently spend money.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// FileName is the base name of the configuration file in the user's home
// directory. The leading dot keeps it out of casual directory listings, and the
// missing extension keeps it identifiable in `ls -a`.
const FileName = ".ghostwriterconf"

// FileMode is the permission bits for the configuration file. It contains an
// API key, so it must not be group- or world-readable.
const FileMode = 0o600

// EnvPrefix is prepended to the upper-cased key name to form the environment
// variable that overrides that key. For example, model is overridden by
// GHOSTWRITER_MODEL.
const EnvPrefix = "GHOSTWRITER_"

// Tier names one slot in the three-model pipeline. The router picks between the
// draft and premium tiers; it never writes lyrics itself.
type Tier string

// Pipeline tiers. Draft carries the volume, premium is reserved for the passes
// where quality matters more than price.
const (
	TierRouter  Tier = "router"
	TierDraft   Tier = "draft"
	TierPremium Tier = "premium"
)

// Tiers lists the pipeline in escalation order, cheapest first.
func Tiers() []Tier { return []Tier{TierRouter, TierDraft, TierPremium} }

// Valid reports whether t names a known tier.
func (t Tier) Valid() bool {
	switch t {
	case TierRouter, TierDraft, TierPremium:
		return true
	}
	return false
}

// ParseTier accepts a tier name or the aliases "auto", "cheap", and "best".
// "auto" is handled by the caller and reported as TierAuto so the router can
// decide.
func ParseTier(s string) (Tier, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(TierRouter):
		return TierRouter, nil
	case string(TierDraft), "cheap", "workhorse":
		return TierDraft, nil
	case string(TierPremium), "best", "polish":
		return TierPremium, nil
	case "auto":
		return TierAuto, nil
	}
	return "", fmt.Errorf("unknown tier %q (use auto, draft, or premium)", s)
}

// TierAuto asks the router to choose.
const TierAuto Tier = "auto"

// Model is one provider model plus the prices used to enforce the cost caps.
// Prices are dollars per million tokens and are configurable because the same
// model is billed differently by different routers.
type Model struct {
	ID string
	// InputPricePer1MUSD and OutputPricePer1MUSD translate usage into dollars.
	InputPricePer1MUSD  float64
	OutputPricePer1MUSD float64
	// Reasoning enables provider-side reasoning tokens. Drafting turns it off
	// so that every paid token lands in the lyric.
	Reasoning bool
}

// Config holds the endpoint, credentials, model routing, and spend limits for
// one user. The zero value is not usable: call Default and layer overrides.
type Config struct {
	// BaseURL is the root of the OpenAI-compatible API, for example
	// https://openrouter.ai/api/v1. The client appends /chat/completions.
	BaseURL string
	// APIKey is sent as a bearer token.
	APIKey string
	// Models maps each tier to its model and prices.
	Models map[Tier]Model
	// MaxTokensPerCall caps the generated tokens for one request.
	MaxTokensPerCall int
	// MaxCostPerCallUSD caps the worst-case cost of one request.
	MaxCostPerCallUSD float64
	// MaxCostTotalUSD caps the sum of all recorded successful requests.
	MaxCostTotalUSD float64
	// RequestTimeout bounds one HTTP round trip.
	RequestTimeout time.Duration
	// Temperature is passed through to the provider.
	Temperature float64
	// ProviderSort pins OpenRouter provider routing. "price" selects floor
	// pricing; an empty string leaves the provider default.
	ProviderSort string
	// RouterEnabled allows a cheap model call to choose the tier. When false,
	// a deterministic heuristic decides for free.
	RouterEnabled bool
	// SiteURL and SiteName are sent as OpenRouter attribution headers.
	SiteURL  string
	SiteName string
}

// Default returns the configuration used when the file is missing or a key is
// absent. The routing defaults mirror the intended three-model pipeline; the
// price values are conservative estimates that the user should verify against
// their provider's current sheet.
func Default() Config {
	return Config{
		BaseURL: "https://openrouter.ai/api/v1",
		Models: map[Tier]Model{
			TierRouter: {
				ID:                  "openai/gpt-oss-20b",
				InputPricePer1MUSD:  0.05,
				OutputPricePer1MUSD: 0.20,
			},
			TierDraft: {
				ID:                  "deepseek/deepseek-v4.1-flash-1214",
				InputPricePer1MUSD:  0.03,
				OutputPricePer1MUSD: 0.12,
			},
			TierPremium: {
				ID:                  "anthropic/claude-haiku-5.5",
				InputPricePer1MUSD:  1.00,
				OutputPricePer1MUSD: 5.00,
			},
		},
		MaxTokensPerCall:  1200,
		MaxCostPerCallUSD: 0.02,
		MaxCostTotalUSD:   2.00,
		RequestTimeout:    90 * time.Second,
		Temperature:       0.8,
		ProviderSort:      "price",
		RouterEnabled:     true,
		SiteName:          "ghostwriter",
	}
}

// Model returns the model configured for a tier. The zero Model means the tier
// is unconfigured and the caller must fail before sending a request.
func (c Config) Model(t Tier) Model {
	if c.Models == nil {
		return Model{}
	}
	return c.Models[t]
}

// SetModel records a model id for a tier, keeping its prices unless the caller
// supplies new ones. `ghostwriter model set` uses it to avoid stale pricing
// after a switch.
func (c *Config) SetModel(t Tier, m Model) {
	if c.Models == nil {
		c.Models = map[Tier]Model{}
	}
	existing := c.Models[t]
	if m.InputPricePer1MUSD == 0 && m.OutputPricePer1MUSD == 0 {
		m.InputPricePer1MUSD = existing.InputPricePer1MUSD
		m.OutputPricePer1MUSD = existing.OutputPricePer1MUSD
	}
	c.Models[t] = m
}

// Path returns the configuration file location for the current user.
// GHOSTWRITER_CONFIG overrides the location, which tests and multi-account
// setups use to keep spend ledgers separate.
func Path() (string, error) {
	if custom := os.Getenv(EnvPrefix + "CONFIG"); custom != "" {
		return custom, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home directory: %w", err)
	}
	return filepath.Join(home, FileName), nil
}

// Load reads the configuration file, applies environment overrides, and returns
// the result together with any non-fatal problems such as unknown keys or
// malformed lines. A missing file is not an error: the defaults are returned so
// that `ghostwriter init` can run before installation finishes.
func Load() (Config, []string, error) {
	path, err := Path()
	if err != nil {
		return Config{}, nil, err
	}
	return LoadFile(path)
}

// LoadFile is Load with an explicit path. Tests and the --config flag use it.
func LoadFile(path string) (Config, []string, error) {
	cfg := Default()
	values, warnings, err := ReadFile(path)
	if err != nil {
		return Config{}, nil, err
	}
	// Surface unknown keys before applying: a misspelled cap silently falling
	// back to its default is the failure this file format must not have.
	known := make(map[string]bool, len(KnownKeys()))
	for _, k := range KnownKeys() {
		known[k] = true
	}
	for key := range values {
		if !known[key] {
			warnings = append(warnings, fmt.Sprintf("%s: unknown key %q ignored", path, key))
		}
	}
	if err := cfg.apply(values); err != nil {
		return Config{}, warnings, err
	}
	warnings = append(warnings, cfg.applyEnv()...)
	return cfg, warnings, nil
}

// ReadFile parses a key=value file into a map. Blank lines and lines starting
// with # are ignored; surrounding quotes on a value are stripped. It reports
// syntactically broken lines as warnings instead of failing, because a single
// stray line should not stop a draft that is otherwise affordable.
func ReadFile(path string) (map[string]string, []string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil, nil
		}
		return nil, nil, fmt.Errorf("open config %s: %w", path, err)
	}
	defer f.Close()

	values := make(map[string]string)
	var warnings []string
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			warnings = append(warnings, fmt.Sprintf("%s:%d: ignoring line without '='", path, lineNo))
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if key == "" {
			warnings = append(warnings, fmt.Sprintf("%s:%d: ignoring empty key", path, lineNo))
			continue
		}
		values[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, warnings, fmt.Errorf("read config %s: %w", path, err)
	}
	return values, warnings, nil
}

// KnownKeys lists the keys the file format accepts, in display order. The shell
// scripts and `ghostwriter config show` use it to stay in sync with the parser.
func KnownKeys() []string {
	return []string{
		"base_url",
		"api_key",
		"router_model",
		"router_input_per_1m_usd",
		"router_output_per_1m_usd",
		"draft_model",
		"draft_input_per_1m_usd",
		"draft_output_per_1m_usd",
		"draft_reasoning",
		"premium_model",
		"premium_input_per_1m_usd",
		"premium_output_per_1m_usd",
		"max_tokens_per_call",
		"max_cost_per_call_usd",
		"max_cost_total_usd",
		"request_timeout_seconds",
		"temperature",
		"provider_sort",
		"router_enabled",
		"site_url",
		"site_name",
	}
}

// tierKey maps a tier to the prefix its keys use, for example draft_model.
func tierKey(t Tier) string { return strings.ToLower(string(t)) }

// ModelKey returns the configuration key that holds a tier's model id.
func ModelKey(t Tier) string { return tierKey(t) + "_model" }

// InputPriceKey returns the configuration key for a tier's input price.
func InputPriceKey(t Tier) string { return tierKey(t) + "_input_per_1m_usd" }

// OutputPriceKey returns the configuration key for a tier's output price.
func OutputPriceKey(t Tier) string { return tierKey(t) + "_output_per_1m_usd" }

// apply copies recognised values onto cfg. Unknown keys become warnings so a
// misspelled cap cannot quietly fall back to the default.
func (c *Config) apply(values map[string]string) error {
	var err error
	for _, key := range sortedKeys(values) {
		value := values[key]
		switch key {
		case "base_url":
			c.BaseURL = strings.TrimRight(value, "/")
		case "api_key":
			c.APIKey = value
		case "router_model", "draft_model", "premium_model":
			t := Tier(strings.TrimSuffix(key, "_model"))
			m := c.Model(t)
			m.ID = value
			c.SetModel(t, m)
		case "router_input_per_1m_usd", "draft_input_per_1m_usd", "premium_input_per_1m_usd":
			t := Tier(strings.TrimSuffix(key, "_input_per_1m_usd"))
			m := c.Model(t)
			m.InputPricePer1MUSD, err = floatValue(value)
			c.SetModel(t, m)
		case "router_output_per_1m_usd", "draft_output_per_1m_usd", "premium_output_per_1m_usd":
			t := Tier(strings.TrimSuffix(key, "_output_per_1m_usd"))
			m := c.Model(t)
			m.OutputPricePer1MUSD, err = floatValue(value)
			c.SetModel(t, m)
		case "draft_reasoning":
			m := c.Model(TierDraft)
			m.Reasoning, err = boolValue(value)
			c.SetModel(TierDraft, m)
		case "max_tokens_per_call":
			c.MaxTokensPerCall, err = intValue(value)
		case "max_cost_per_call_usd":
			c.MaxCostPerCallUSD, err = floatValue(value)
		case "max_cost_total_usd":
			c.MaxCostTotalUSD, err = floatValue(value)
		case "request_timeout_seconds":
			var seconds int
			seconds, err = intValue(value)
			if err == nil {
				c.RequestTimeout = time.Duration(seconds) * time.Second
			}
		case "temperature":
			c.Temperature, err = floatValue(value)
		case "provider_sort":
			c.ProviderSort = value
		case "router_enabled":
			c.RouterEnabled, err = boolValue(value)
		case "site_url":
			c.SiteURL = value
		case "site_name":
			c.SiteName = value
		}
		if err != nil {
			return fmt.Errorf("config key %q: %w", key, err)
		}
	}
	return nil
}

// applyEnv layers GHOSTWRITER_* variables over the file values and returns a
// warning for each variable that is set but unparsable, matching the tolerance
// of file parsing.
func (c *Config) applyEnv() []string {
	var warnings []string
	str := func(key string, dst *string) {
		if v, ok := os.LookupEnv(EnvPrefix + key); ok && v != "" {
			*dst = strings.TrimRight(v, "/")
		}
	}
	str("BASE_URL", &c.BaseURL)
	str("API_KEY", &c.APIKey)
	str("PROVIDER_SORT", &c.ProviderSort)
	str("SITE_URL", &c.SiteURL)
	str("SITE_NAME", &c.SiteName)

	modelEnv := map[string]Tier{
		"ROUTER_MODEL":  TierRouter,
		"DRAFT_MODEL":   TierDraft,
		"PREMIUM_MODEL": TierPremium,
	}
	for key, t := range modelEnv {
		v, ok := os.LookupEnv(EnvPrefix + key)
		if !ok || v == "" {
			continue
		}
		m := c.Model(t)
		m.ID = v
		c.SetModel(t, m)
	}

	priceEnv := map[string]struct {
		tier  Tier
		input bool
	}{
		"ROUTER_INPUT_PER_1M_USD":   {TierRouter, true},
		"ROUTER_OUTPUT_PER_1M_USD":  {TierRouter, false},
		"DRAFT_INPUT_PER_1M_USD":    {TierDraft, true},
		"DRAFT_OUTPUT_PER_1M_USD":   {TierDraft, false},
		"PREMIUM_INPUT_PER_1M_USD":  {TierPremium, true},
		"PREMIUM_OUTPUT_PER_1M_USD": {TierPremium, false},
	}
	for key, spec := range priceEnv {
		v, ok := os.LookupEnv(EnvPrefix + key)
		if !ok || v == "" {
			continue
		}
		f, err := floatValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %s%s: %v", EnvPrefix, key, err))
			continue
		}
		m := c.Model(spec.tier)
		if spec.input {
			m.InputPricePer1MUSD = f
		} else {
			m.OutputPricePer1MUSD = f
		}
		c.SetModel(spec.tier, m)
	}

	if v, ok := os.LookupEnv(EnvPrefix + "MAX_TOKENS_PER_CALL"); ok && v != "" {
		n, err := intValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %sMAX_TOKENS_PER_CALL: %v", EnvPrefix, err))
		} else {
			c.MaxTokensPerCall = n
		}
	}

	floats := map[string]*float64{
		"MAX_COST_PER_CALL_USD": &c.MaxCostPerCallUSD,
		"MAX_COST_TOTAL_USD":    &c.MaxCostTotalUSD,
		"TEMPERATURE":           &c.Temperature,
	}
	for key, dst := range floats {
		v, ok := os.LookupEnv(EnvPrefix + key)
		if !ok || v == "" {
			continue
		}
		f, err := floatValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %s%s: %v", EnvPrefix, key, err))
			continue
		}
		*dst = f
	}

	if v, ok := os.LookupEnv(EnvPrefix + "REQUEST_TIMEOUT_SECONDS"); ok && v != "" {
		n, err := intValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %sREQUEST_TIMEOUT_SECONDS: %v", EnvPrefix, err))
		} else {
			c.RequestTimeout = time.Duration(n) * time.Second
		}
	}

	if v, ok := os.LookupEnv(EnvPrefix + "ROUTER_ENABLED"); ok && v != "" {
		b, err := boolValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %sROUTER_ENABLED: %v", EnvPrefix, err))
		} else {
			c.RouterEnabled = b
		}
	}

	if v, ok := os.LookupEnv(EnvPrefix + "DRAFT_REASONING"); ok && v != "" {
		b, err := boolValue(v)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("env %sDRAFT_REASONING: %v", EnvPrefix, err))
		} else {
			m := c.Model(TierDraft)
			m.Reasoning = b
			c.SetModel(TierDraft, m)
		}
	}

	// A bare OPENAI_API_KEY or OPENROUTER_API_KEY is common enough to honour as
	// a last resort so that users do not have to duplicate a key they already
	// export.
	if c.APIKey == "" {
		c.APIKey = os.Getenv("OPENROUTER_API_KEY")
	}
	if c.APIKey == "" {
		c.APIKey = os.Getenv("OPENAI_API_KEY")
	}
	return warnings
}

// Validate rejects configurations that cannot produce a successful request.
// It runs before any network call so that failures are free.
func (c Config) Validate() error {
	switch {
	case c.BaseURL == "":
		return errors.New("config: base_url is empty")
	case c.APIKey == "":
		return errors.New("config: api_key is empty (set it in ~/.ghostwriterconf, GHOSTWRITER_API_KEY, or OPENROUTER_API_KEY)")
	case c.MaxTokensPerCall <= 0:
		return errors.New("config: max_tokens_per_call must be positive")
	case c.MaxCostPerCallUSD < 0, c.MaxCostTotalUSD < 0:
		return errors.New("config: cost caps must not be negative")
	case c.RequestTimeout <= 0:
		return errors.New("config: request_timeout_seconds must be positive")
	}
	for _, t := range Tiers() {
		m := c.Model(t)
		if m.ID == "" {
			return fmt.Errorf("config: %s_model is empty", tierKey(t))
		}
		if m.InputPricePer1MUSD < 0 || m.OutputPricePer1MUSD < 0 {
			return fmt.Errorf("config: %s prices must not be negative", tierKey(t))
		}
	}
	return nil
}

// Save writes the configuration atomically with FileMode. Existing file
// contents are replaced, so callers that must preserve unknown keys should
// read them first.
func (c Config) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, FileName+".tmp*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(FileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.WriteString(c.Render()); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("install config: %w", err)
	}
	return nil
}

// Render returns the file body, including comments that explain each cap.
func (c Config) Render() string {
	var b strings.Builder
	b.WriteString("# ghostwriter configuration. Keep this file at chmod 600.\n")
	b.WriteString("# Every value here can be overridden by a GHOSTWRITER_* environment\n")
	b.WriteString("# variable or by a command flag; the file is only the base layer.\n")
	write := func(key, value, note string) {
		fmt.Fprintf(&b, "\n# %s\n%s=%s\n", note, key, value)
	}
	write("base_url", c.BaseURL, "Root of any OpenAI-compatible endpoint (OpenRouter by default).")
	write("api_key", c.APIKey, "Bearer token. Ghostwriter never prints this value.")
	for _, t := range Tiers() {
		m := c.Model(t)
		prefix := tierKey(t)
		note := map[Tier]string{
			TierRouter:  "Cheap router that reads section context and picks a tier.",
			TierDraft:   "High-volume lyric drafting, rhyme rerolls, and line tweaks.",
			TierPremium: "Heavyweight passes: hook, cadence, final polish.",
		}[t]
		fmt.Fprintf(&b, "\n# %s\n", note)
		fmt.Fprintf(&b, "%s_model=%s\n", prefix, m.ID)
		fmt.Fprintf(&b, "%s_input_per_1m_usd=%s\n", prefix, formatFloat(m.InputPricePer1MUSD))
		fmt.Fprintf(&b, "%s_output_per_1m_usd=%s\n", prefix, formatFloat(m.OutputPricePer1MUSD))
		if t == TierDraft {
			fmt.Fprintf(&b, "\n# Reasoning tokens are disabled for drafting so paid tokens land in the lyric.\n")
			fmt.Fprintf(&b, "draft_reasoning=%t\n", m.Reasoning)
		}
	}
	write("max_tokens_per_call", strconv.Itoa(c.MaxTokensPerCall), "Hard cap on generated tokens for one request.")
	write("max_cost_per_call_usd", formatFloat(c.MaxCostPerCallUSD), "Refuse any single request whose worst-case cost exceeds this.")
	write("max_cost_total_usd", formatFloat(c.MaxCostTotalUSD), "Refuse requests once recorded spend reaches this.")
	write("request_timeout_seconds", strconv.Itoa(int(c.RequestTimeout/time.Second)), "Upper bound on one HTTP round trip.")
	write("temperature", formatFloat(c.Temperature), "Sampling temperature passed to the provider.")
	write("provider_sort", c.ProviderSort, "OpenRouter provider routing; \"price\" pins floor pricing. Empty leaves it to the provider.")
	write("router_enabled", strconv.FormatBool(c.RouterEnabled), "Let the router model choose the tier; false uses a free heuristic.")
	write("site_url", c.SiteURL, "Optional OpenRouter attribution URL (HTTP-Referer).")
	write("site_name", c.SiteName, "Optional OpenRouter attribution name (X-Title).")
	return b.String()
}

// SetKey updates one key in the file without disturbing comments, unknown keys,
// or the order of existing entries. `ghostwriter config set` and `ghostwriter
// model set` use it so that the shell scripts can rely on the same file format.
//
// The value is validated against the parser before anything is written, so a
// rejected key or a non-numeric price leaves the file untouched.
func SetKey(path, key, value string) error {
	known := false
	for _, k := range KnownKeys() {
		if k == key {
			known = true
			break
		}
	}
	if !known {
		return fmt.Errorf("unknown config key %q (known keys: %s)", key, strings.Join(KnownKeys(), ", "))
	}
	probe := Default()
	if err := probe.apply(map[string]string{key: value}); err != nil {
		return err
	}

	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read config %s: %w", path, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(existing), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if k, _, ok := strings.Cut(trimmed, "="); ok && strings.TrimSpace(k) == key {
			lines[i] = key + "=" + value
			replaced = true
			break
		}
	}
	if !replaced {
		lines = append(lines, key+"="+value)
	}
	body := strings.Join(lines, "\n") + "\n"
	return writeAtomic(path, []byte(body), FileMode)
}

// writeAtomic replaces path with data using a temporary file in the same
// directory, so readers never observe a half-written configuration.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, FileName+".tmp*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	return os.Rename(name, path)
}

// EnsureFile writes the default configuration only when path does not exist,
// returning created=true when it wrote something. The install and update
// scripts rely on this to avoid clobbering keys the user has already set.
func EnsureFile(path string, cfg Config) (created bool, err error) {
	if _, statErr := os.Stat(path); statErr == nil {
		// Repair permissions on an existing file: an install must never leave
		// credentials world-readable, even if the file predates the current run.
		return false, os.Chmod(path, FileMode)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, fmt.Errorf("stat config %s: %w", path, statErr)
	}
	return true, cfg.Save(path)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func intValue(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("expected an integer, got %q", s)
	}
	return n, nil
}

func floatValue(s string) (float64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, fmt.Errorf("expected a number, got %q", s)
	}
	return f, nil
}

func boolValue(s string) (bool, error) {
	b, err := strconv.ParseBool(strings.TrimSpace(s))
	if err != nil {
		return false, fmt.Errorf("expected true or false, got %q", s)
	}
	return b, nil
}

func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}
