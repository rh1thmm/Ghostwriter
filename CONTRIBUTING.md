# Contributing

## Prerequisites

- Go 1.24 or newer
- No API key is needed for the default test suite. Tests use `httptest` servers
  and temporary directories.

## Build and test

```bash
go build ./...
go test ./...
go vet ./...
gofmt -l .          # should print nothing
```

Or, with the Makefile:

```bash
make check          # fmt, vet, test
make install        # build to ~/.local/bin
```

To try the CLI against a fake provider without spending money, run a throwaway
OpenAI-compatible server and point the tool at it:

```bash
export GHOSTWRITER_BASE_URL=http://127.0.0.1:8799/v1
export GHOSTWRITER_API_KEY=fake
ghostwriter init /tmp/song --no-input --structure verse-chorus
ghostwriter draft --dry-run
```

## Layout

| Path | Responsibility |
| --- | --- |
| `main.go` | process entry, exit codes |
| `internal/cli` | cobra commands, budget guard, output formatting |
| `internal/config` | `~/.ghostwriterconf` parsing, overrides, atomic writes |
| `internal/song` | song directory, sections, summaries, ledger, line ranges |
| `internal/compose` | prompt assembly, context compression, reply parsing |
| `internal/llm` | OpenAI-compatible client, usage, cost math |
| `internal/lint` | offline checks |
| `internal/view` | minimal HTML lyric page served by `view` |
| `internal/ui` | ANSI prompts with non-interactive defaults |

Keep `compose` and `lint` pure where possible: they take in-memory state and
return values, which is what makes the cost-bearing paths testable without a
network.

## Guidelines

- Every exported identifier needs a doc comment that explains *why* it exists,
  not a restatement of its signature.
- New prompt text must say what it costs. If a change makes prompts longer,
  quantify the effect on a typical draft in the pull request.
- New budget behaviour must fail closed: a request that cannot be priced is
  refused, not sent.
- Never log or print `api_key`. `config show` masks it; keep it that way.
- Error messages should name the fix. Example: `unknown section "chorus9" (have
  verse1, chorus1, ...)`.
- Add a test for any change to line-range handling, cost math, or reply parsing.

## Adding a lint rule

1. Implement it in `internal/lint`, anchored to a section id and line when
   possible.
2. Choose the severity deliberately:
   - `Error` blocks a batch draft.
   - `Warning` is advisory and becomes fatal only with `--strict`.
   - `Info` is a note.
3. Add a test to `internal/lint/lint_test.go` that fails without the rule.
4. If the rule is heuristic, say so in the message and prefer `Info` over
   `Warning`.

## Changing the song format

`internal/song` owns the format. When adding a field:

- keep it optional so existing directories still load
- default it in `Load` rather than failing
- document it in `README.md` and `docs/architecture.md`

## Pull requests

- `make check` passes.
- The change is focused; unrelated formatting goes in its own commit.
- User-visible changes are added to `CHANGELOG.md` under `Unreleased`.
