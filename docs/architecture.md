# Architecture

ghostwriter is a pipeline with one rule: spend money last. Every command builds
its state from disk, runs the free checks, prices the request, and only then
opens a connection.

## Data flow

```
ghostwriter draft chorus1
        │
        ├── song.Load            song.json + sections/ + summaries.json
        ├── lint.Check           offline; errors abort before any call
        ├── compose.DraftMessages
        │     ├── target section in full
        │     ├── one summary line per other section
        │     └── last line of the preceding section
        ├── budget guard         worst-case cost vs per-call and total caps
        ├── llm.Chat             router call, then draft call
        └── song.RecordSection   section, summary, revision, ledger
```

`--dry-run` stops after prompt assembly and prints the same prompt plus the
estimate.

## Cost model

Token counts are estimated as `runes / 4` (rounded up), which is deliberately
conservative because the estimate gates spending. Prompt tokens also include a
small per-message overhead for roles and formatting.

For a tier with input price `pin` and output price `pout`, both in dollars per
million tokens:

```
cost(prompt, output) = prompt/1e6 * pin + output/1e6 * pout
worst_case = cost(prompt_estimate, max_output_tokens)
```

`max_output_tokens` is the smaller of `max_tokens_per_call` and a role-based
allowance (`max_lines * 20 + 80`), which keeps a four-line chorus from reserving
room for a full verse.

The guard refuses a request when:

- `worst_case > max_cost_per_call_usd`, or
- `recorded_total + worst_case > max_cost_total_usd`.

`recorded_total` is the sum of `cost_usd` over `events.jsonl` entries with
`status == "ok"`. Failed requests are logged with zero cost. When the provider
returns a real cost in `usage.total_cost`, that value is recorded instead of the
estimate.

## Routing

`chooseTier` implements escalation:

1. If routing is disabled, `--dry-run` is active, or the router call would cross
   a cap, use `compose.HeuristicTier`.
2. Otherwise call the router model with song identity, section metadata, the
   first and last line of the target, summaries, and the instruction.
3. Parse `{"tier": "draft"|"premium"}` leniently. Anything unparsable, including
   `"router"`, degrades to the workhorse tier.
4. Record the router call in the ledger, including its own cost.

The heuristic mirrors the router prompt so behaviour does not change wildly when
routing is unavailable: premium for hooks, cadence, meter, polish, final pass,
and for an untouched chorus; workhorse for everything else.

`--tier draft|premium` bypasses routing entirely.

## Context compression

`compose.ContextBlock` is the compression boundary:

- Every non-target section contributes exactly one summary line, or
  `starts: <first line>` when the summary is stale or missing, or
  `(not written yet)`.
- The previous section contributes one line, labelled as a lead-in, so the model
  can continue the meter without shipping that section.
- The target travels in full only when it already has lyrics (a redraft) or as a
  numbered selection for a tweak.

Consequences:

- Prompt size grows with the number of sections, not with their length.
- Editing a section by hand invalidates its summary; the first line is sent until
  the next draft or tweak refreshes it.
- Cross-section repetition is possible because sections are summarized, not
  quoted. `lint` reports repeated lines as notes.

## Reply contract

Drafts and tweaks request a single JSON object:

```json
{"summary": "one line", "lines": ["..."]}
```

`compose.ParseSection` locates the outermost JSON object rather than assuming the
reply starts with one, then falls back to plain-text lines. Lines are normalised
(single spaces, no empties, capped at 160 runes) and the summary falls back to
the first line. A reply with no lines is an error.

For a tweak, `song.ReplaceRanges` requires the replacement to have exactly as many
lines as the selection. This is what keeps absolute line numbers meaningful
across iterations; a mismatch is rejected and the file is not touched.

## Persistence order

`Song.RecordSection` writes, in order:

1. the section file (atomic rename)
2. `summaries.json` (atomic rename, new hash)
3. `song.json` (revision bump, atomic rename)
4. one line appended to `events.jsonl`

A crash between steps can leave a stale summary, which `lint` reports. It cannot
leave a half-written lyric or a ledger entry for a section that was not saved.

## Failure modes

| Failure | Behaviour |
| --- | --- |
| config missing | defaults are used; `init` creates the file |
| API key missing | paid commands fail before any network call |
| malformed config line | warning; other keys still load |
| unknown config key | warning; the key is ignored rather than guessed |
| lint errors | batch draft aborts; `--skip-lint` overrides |
| budget cap exceeded | request refused, exit 1, no network call |
| router error | warning, heuristic fallback, draft proceeds |
| provider 429/502/503/504 | retried twice with backoff |
| provider 4xx | immediate error with the provider message |
| reply has wrong line count | tweak rejected, file unchanged |
| reply is not JSON | plain-text lines are used if any exist |

## Extension points

- **New lint rule**: add it to `internal/lint`, choose a severity, add a test.
  See `CONTRIBUTING.md`.
- **New endpoint provider**: `internal/llm` already speaks the OpenAI chat
  completions shape. Provider-specific fields belong behind the `isOpenRouter`
  check so stricter self-hosted servers keep working.
- **Preview UI**: `internal/view` renders the same sections order as export,
  with no state. Keep it dependency-free and loopback-only.
- **New export format**: `renderExport` in `internal/cli/export.go` is pure; add a
  case and a test.
- **New structure preset**: add an entry to `song.Presets`.
