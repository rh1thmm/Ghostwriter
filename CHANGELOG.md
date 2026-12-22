# Changelog

All notable changes to this project are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `draft --fresh` hides the previous version of a section so a redraft writes new
  lines instead of paraphrasing itself.
- `--temperature` on `draft` and `tweak` for one-pass variation.
- A warning when 50% or more of a redraft's lines are unchanged, naming `--fresh`.

### Fixed

- The router no longer disables reasoning for every model; providers that refuse
  the field get one retry without it, and the refusal is remembered for the rest
  of the process. This removes the repeated 400 on `gpt-oss` endpoints.
- The instruction now precedes the previous version in the prompt and is marked
  as overriding it; the style rules no longer tell the model to preserve the
  song direction when the instruction changes it.

## [0.1.0]

### Added

- `ghostwriter init` with optional onboarding for title, genre, direction,
  keywords, and structure, plus `--no-input` for scripted use.
- Song directories containing `song.json`, plain-text `sections/`,
  one-line `summaries.json`, and an append-only `events.jsonl` ledger.
- `ghostwriter draft` with context compression: the target section is sent in
  full, other sections as summaries, and the previous section's last line as a
  lead-in.
- `ghostwriter tweak` with absolute line selections (`2`, `2-3`, `1-2,5`), a
  line-count-preserving replacement contract, and `--reroll` to compare several
  candidates.
- Three-model routing across router, workhorse, and premium tiers, with
  OpenRouter provider routing pinned to floor pricing and reasoning disabled for
  the drafting tier.
- Hard per-call and total cost caps enforced against the worst-case estimate
  before every request; recorded spend comes from provider usage when available.
- `ghostwriter lint` with offline structure, line-budget, duplicate, keyword,
  summary, and stock-phrase checks; `--strict` and `--json` modes.
- `ghostwriter export` to markdown, plain text, or JSON.
- `ghostwriter view`: a loopback-only, chrome-free page that renders the song
  and follows edits on disk.
- `ghostwriter status`, `ghostwriter model`, and `ghostwriter config`
  (`show`, `path`, `keys`, `set`, `init`).
- `--dry-run` that prints the exact prompt and cost estimate without sending a
  request and without requiring an API key.
- Batched drafts copy a repeated chorus from the first written chorus at no
  cost, unless `--reuse=false` is passed.
- `install.sh`, `update.sh`, and `uninstall.sh` for a local build with atomic
  binary replacement and non-destructive configuration handling.
