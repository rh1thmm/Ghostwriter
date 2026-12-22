# ghostwriter

**Want to further lobotomize yourself with AI reliance?** Same. This is a tiny
Go CLI that drafts and revises song lyrics through any OpenAI-compatible
endpoint, so you can contribute even less to your own art.

It sends the target section in full, one-line summaries of everything else, and
refuses to spend money until local lint and hard cost caps pass. Cheaper than a
co-writer. Less likely to ask for credit.

```console
git clone https://github.com/drhythm/ghostwriter
cd ghostwriter
./install.sh
ghostwriter config set api_key sk-or-...
ghostwriter init ~/songs/gravel-road --no-input --title "Gravel Road" \
    --genre "indie folk" --direction "leaving a small town"
ghostwriter draft --dry-run     # prompt + worst-case cost, sends nothing
ghostwriter draft               # writes the empty sections
ghostwriter tweak chorus1 --lines 2-3 -i "make the hook land harder"
ghostwriter view                # bare local lyric page
```

**Ghostwriter writes the lyrics. You keep the royalties and the blame.**

## Docs

- [Manual](docs/usage.md): configuration, commands, lint rules, cost control
- [Architecture](docs/architecture.md): data flow and failure modes
- [Contributing](CONTRIBUTING.md) · [Changelog](CHANGELOG.md) · [MIT License](LICENSE)

Requires Go 1.24+. No API key needed for `--dry-run`.
