#!/usr/bin/env bash
# Pull the latest source, rebuild, and swap the binary in place.
#
# The swap is a rename inside ~/.local/bin, so a running `ghostwriter` keeps its
# old inode and the next invocation gets the new build. Configuration, song
# directories, and the spend ledger are untouched.
set -euo pipefail

repo_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin_dir="${GHOSTWRITER_BIN_DIR:-$HOME/.local/bin}"
target="$bin_dir/ghostwriter"

pull=1
for arg in "$@"; do
	case "$arg" in
	--no-pull) pull=0 ;;
	-h | --help)
		printf 'usage: update.sh [--no-pull]\n'
		exit 0
		;;
	*)
		printf 'update.sh: unknown argument %s\n' "$arg" >&2
		exit 2
		;;
	esac
done

if ! command -v go >/dev/null 2>&1; then
	printf 'update.sh: the Go toolchain is required\n' >&2
	exit 1
fi

if [ "$pull" -eq 1 ] && [ -d "$repo_dir/.git" ]; then
	printf 'pulling %s\n' "$repo_dir"
	git -C "$repo_dir" pull --ff-only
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
cp "$tmp_dir/ghostwriter" "$bin_dir/.ghostwriter.new"
chmod 0755 "$bin_dir/.ghostwriter.new"
mv -f "$bin_dir/.ghostwriter.new" "$target"

printf 'updated %s\n' "$target"
if [ -n "${GHOSTWRITER_CONFIG:-}" ]; then
	printf 'configuration left untouched: %s\n' "$GHOSTWRITER_CONFIG"
else
	printf 'configuration left untouched: %s\n' "$HOME/.ghostwriterconf"
fi
