#!/usr/bin/env bash
# Build ghostwriter and install the binary to ~/.local/bin.
#
# The configuration file is created only when it does not already exist. An
# existing ~/.ghostwriterconf is never rewritten: it holds the API key and the
# spend caps, and losing those to an install would be worse than a stale binary.
set -euo pipefail

repo_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin_dir="${GHOSTWRITER_BIN_DIR:-$HOME/.local/bin}"
config_path="${GHOSTWRITER_CONFIG:-$HOME/.ghostwriterconf}"

if ! command -v go >/dev/null 2>&1; then
	printf 'install.sh: the Go toolchain is required (https://go.dev/dl/)\n' >&2
	exit 1
fi

version="$(cd "$repo_dir" && git describe --tags --always --dirty 2>/dev/null || echo dev)"
ldflags="-s -w -X github.com/drhythm/ghostwriter/internal/cli.Version=${version}"

printf 'building ghostwriter %s\n' "$version"
tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

(
	cd "$repo_dir"
	CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$tmp_dir/ghostwriter" .
)

mkdir -p "$bin_dir"
# Copy beside the target, then rename. A rename within one directory is atomic,
# so an interrupted install never leaves a half-written binary in PATH.
cp "$tmp_dir/ghostwriter" "$bin_dir/.ghostwriter.new"
chmod 0755 "$bin_dir/.ghostwriter.new"
mv -f "$bin_dir/.ghostwriter.new" "$bin_dir/ghostwriter"

printf 'installed %s\n' "$bin_dir/ghostwriter"

"$bin_dir/ghostwriter" config init

case ":$PATH:" in
*":$bin_dir:"*) ;;
*)
	printf '\nwarning: %s is not on PATH\n' "$bin_dir" >&2
	printf 'add this to your shell profile:\n  export PATH="%s:$PATH"\n' "$bin_dir" >&2
	;;
esac

printf '\nnext:\n'
printf '  ghostwriter init ~/songs/my-song --no-input --title "My Song"\n'
printf '  ghostwriter draft --dry-run    # free: prompt and worst-case cost\n'
printf '  ghostwriter draft              # write the empty sections\n'

if [ -z "$(grep -E '^api_key=.+' "$config_path" 2>/dev/null || true)" ]; then
	printf '\nwarning: %s has no api_key yet\n' "$config_path" >&2
	printf 'set one with: ghostwriter config set api_key <key>\n' >&2
fi
