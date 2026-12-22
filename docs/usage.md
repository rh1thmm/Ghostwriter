# ghostwriter manual

Detailed usage, configuration, cost control, and lint rules.

A single-binary Go CLI that drafts and revises song lyrics against any
OpenAI-compatible endpoint. It keeps iteration cheap: the target section travels
in full, every other section travels as a one-line summary, hard token and cost
caps are checked before each request, and free local lint runs before any call.

```console
$ ghostwriter init ~/songs/gravel-road --no-input --title "Gravel Road" \
    --genre "indie folk" --direction "leaving a small town" \
    --keywords "river, gravel" --structure verse-chorus-bridge
$ ghostwriter draft --dry-run     # prompt + worst-case cost, sends nothing
$ ghostwriter draft               # writes every empty section
$ ghostwriter tweak chorus1 --lines 2-3 -i "make the hook land harder"
$ ghostwriter export -o gravel-road.md
$ ghostwriter view                # bare lyric page at http://127.0.0.1:<port>/
```

## Why it is cheap

Three things keep a song at fractions of a cent:

1. **Compressed context.** A draft sends the target section plus one-line
   summaries of every other section and the last line of the preceding section.
   The tenth revision is the same size as the first.
2. **Tiered routing.** A cheap router looks at the section and the instruction
   and picks either the workhorse tier (most work) or the premium tier (hooks,
   cadence, final polish). Routing is a small JSON call, not a second draft.
3. **Free checks first.** `lint`, the budget guard, and `--dry-run` all run
   offline. Money is spent last, on a prompt that already passed.

Repeated choruses are copied from the first written chorus at no cost during a
batch draft. A named section is always drafted, so `ghostwriter draft chorus2`
still makes a paid call if you want a different final chorus.

## Install

Requires Go 1.24 or newer.

```bash
git clone https://github.com/drhythm/ghostwriter
cd ghostwriter
./install.sh
```

`install.sh` builds to `~/.local/bin/ghostwriter` and creates
`~/.ghostwriterconf` only if it does not exist. Existing keys are never
overwritten. Build by hand with:

```bash
go build -o ~/.local/bin/ghostwriter .
```

`update.sh` pulls, rebuilds, and swaps the binary atomically. `uninstall.sh`
removes the binary, asks before deleting the configuration, and leaves song
directories alone.

## Configuration

`~/.ghostwriterconf` is a flat `key=value` file, mode `0600`, safe to edit in any
editor. It is created by `ghostwriter init` or `ghostwriter config init`.

```ini
base_url=https://openrouter.ai/api/v1
api_key=sk-or-...

# Router: reads the section and picks a tier. Never writes lyrics.
router_model=openai/gpt-oss-20b
router_input_per_1m_usd=0.05
router_output_per_1m_usd=0.20

# Workhorse: drafting volume, rhyme rerolls, line tweaks.
draft_model=deepseek/deepseek-v4.1-flash-1214
draft_input_per_1m_usd=0.03
draft_output_per_1m_usd=0.12
draft_reasoning=false

# Premium: hooks, complex cadence, final polish.
premium_model=anthropic/claude-haiku-5.5
premium_input_per_1m_usd=1.00
premium_output_per_1m_usd=5.00

max_tokens_per_call=1200
max_cost_per_call_usd=0.02
max_cost_total_usd=2.00
request_timeout_seconds=90
temperature=0.8
provider_sort=price
router_enabled=true
site_url=
site_name=ghostwriter
```

The price defaults above are conservative estimates; check your provider's
current sheet and set them with `ghostwriter model set` or `ghostwriter config
set`. The caps are only as honest as these numbers.

### Overrides

Every key can be overridden by an environment variable: upper-case the key and
prefix `GHOSTWRITER_`, for example `GHOSTWRITER_DRAFT_MODEL`,
`GHOSTWRITER_MAX_COST_TOTAL_USD`, `GHOSTWRITER_API_KEY`. `GHOSTWRITER_CONFIG`
relocates the file itself. If no key is configured, `OPENROUTER_API_KEY` and
`OPENAI_API_KEY` are used as a last resort.

Resolution order: defaults, then file, then environment, then flags.

### Routing behaviour

- `draft --tier auto` (default) asks the router model which tier to use.
- The router is skipped by `--no-router`, `router_enabled=false`, and during
  `--dry-run`; a free heuristic then applies: choruses with no instruction and
  instructions mentioning *hook*, *cadence*, *polish*, or *final pass* go to the
  premium tier, everything else to the workhorse tier.
- A router failure or an unaffordable router call falls back to the heuristic;
  routing never blocks the draft.
- `draft_reasoning=false` sends `reasoning: {"enabled": false}` for the workhorse
  tier on OpenRouter so paid tokens land in the lyric. If a provider rejects that
  field, ghostwriter retries once without it and remembers the refusal for the
  rest of the process.
- `provider_sort=price` pins OpenRouter provider routing to floor pricing. Leave
  it empty for endpoints that do not accept the field.

## Commands

| Command | What it does | Network |
| --- | --- | --- |
| `ghostwriter init [dir]` | Onboarding and directory scaffold | no |
| `ghostwriter draft [section...]` | Draft empty sections, or redraft named ones | yes |
| `ghostwriter tweak <section> --lines N-M -i "..."` | Rewrite selected lines only | yes |
| `ghostwriter lint [section]` | Free local checks | no |
| `ghostwriter export [-f md\|txt\|json] [-o file]` | Write the song out | no |
| `ghostwriter view` | Serve the lyrics as a minimal local page | no |
| `ghostwriter status` | Song, routing, spend, lint verdict | no |
| `ghostwriter model [list\|set]` | Inspect or change tiers and prices | no |
| `ghostwriter config [show\|path\|keys\|set\|init]` | Inspect or patch the config | no |
| `ghostwriter version` | Print the build version | no |

Useful flags:

- `--dry-run` prints the exact prompt, the estimated prompt tokens, and the
  worst-case cost. Nothing is sent, and the API key is not required.
- `--skip-lint` bypasses the pre-flight checks. Use it only when you know why
  lint fails.
- `--reroll N` (tweak) generates up to N candidate replacements and keeps the one
  with the fewest local warnings. Each attempt is paid; the default is 1.
- `--force` (draft) redrafts sections that already have lyrics.
- `--fresh` (draft) hides the previous version of a section and writes new lines
  from the brief alone. Use it when a redraft keeps paraphrasing itself.
- `--temperature` (draft, tweak) overrides the configured sampling temperature
  for one pass; `1.1`–`1.3` produces more varied takes.
- `--reuse=false` (draft) stops repeated choruses from being copied for free.
- `-i, --instruction` adds guidance for one pass without touching `song.json`.

### Reiterating a whole song

`draft --all` rewrites every section. Small models anchor on their own previous
output, so a redraft can come back nearly identical even with a new instruction.
Two safeguards:

- The instruction is sent before the previous version and is marked as
  overriding it; the prompt also demands newly written lines.
- `--fresh` removes the previous version entirely.
- If 50% or more of the returned lines match the previous version exactly,
  ghostwriter says so after the call.

```bash
ghostwriter draft --all --fresh -i "same narrator, contemporary diction" --temperature 1.2
```

An instruction can override the song's genre and direction for that pass. To
change them durably, edit `direction` and `keywords` in `song.json` (or rerun
`init` in a new directory); the next drafts use the new brief.

### Preview

`ghostwriter view` starts a loopback-only server and opens the song in the
default browser. The page holds the song title, one heading per written section,
and the lyrics, in a single narrow column, nothing else. It re-reads the files
every 1.5 seconds, so an edit in your editor appears without restarting the
server.

The server binds `127.0.0.1` and picks a free port unless `--port` is given.
`--no-browser` prints the URL without launching a browser. Stop it with ctrl-c;
no song files are modified.

### Exit status

`0` success, `1` failure, `2` unknown flag or argument (cobra). `lint` exits `1`
when it finds errors; `--strict` also fails on warnings. `tweak` refuses a
replacement whose line count differs from the selection and leaves the file
byte-for-byte unchanged.

## The song directory

`ghostwriter init` creates:

```
gravel-road/
├── song.json        # identity, structure, revision
├── sections/
│   ├── verse1.txt   # plain text, one lyric line per line
│   ├── chorus1.txt
│   └── ...
├── summaries.json   # one line per section, plus content hash
└── events.jsonl     # append-only ledger of every request and cost
```

`song.json`:

```json
{
  "title": "Gravel Road",
  "genre": "indie folk",
  "direction": "leaving a small town",
  "keywords": ["river", "gravel"],
  "banned_words": [],
  "sections": [
    {"id": "verse1", "role": "verse", "file": "sections/verse1.txt"},
    {"id": "chorus1", "role": "chorus", "file": "sections/chorus1.txt"}
  ],
  "created_at": "2026-01-01T00:00:00Z",
  "updated_at": "2026-01-01T00:00:00Z",
  "revision": 1
}
```

Sections are editable by hand. If you edit a file, its summary becomes stale;
`lint` reports that, and the next prompt sends the section's first line instead
of the stale summary until a draft or tweak rewrites it.

`events.jsonl` records one JSON object per request: command, section, tier model,
token usage, cost, status, and for tweaks a `diff` of the replaced lines. The
file is never rewritten, so total spend is the sum of successful entries. A
failed request is recorded with `"cost_usd": 0`.

## Lint rules

All checks are local and deterministic. Errors block a batch draft; warnings are
printed.

- missing or unreadable section files, and orphan files not in `song.json`
- empty sections (note), line counts over the role budget
- lines over 80 characters, trailing whitespace
- duplicate lines within a section, repeated lines across sections (note)
- keywords from `song.json` that never appear in the lyrics
- `banned_words` and a short stock-phrase list (`neon`, `shadows`, `echoes`, ...)
- stale summaries
- a loose end-rhyme heuristic for verse-like sections (note only)

## Cost control

Before every request, ghostwriter computes the worst-case cost of the prompt plus
the full output allowance and checks it against `max_cost_per_call_usd` and the
recorded total against `max_cost_total_usd`. A request that would cross either
cap is refused before it reaches the network. Actual spend is read from the
provider's usage block when present, otherwise from the configured prices.

`ghostwriter status` shows recorded spend, token totals, and the last request.
`ghostwriter model list` shows what 1k input + 500 output tokens costs on each
tier.

## Contributing

See [CONTRIBUTING.md](../CONTRIBUTING.md). Changes to prompts, routing, or lint
rules should state the cost effect in the pull request.

## License

MIT. See [LICENSE](../LICENSE).
