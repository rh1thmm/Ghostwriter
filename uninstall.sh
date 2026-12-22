#!/usr/bin/env bash
# Remove the ghostwriter binary. Lyrics are never touched.
#
# The configuration file is only removed after an explicit confirmation. Without
# a terminal, or with --keep-config, it is kept: it holds the API key and the
# spend caps, and silently deleting credentials is not a safe default.
set -euo pipefail

bin_dir="${GHOSTWRITER_BIN_DIR:-$HOME/.local/bin}"
target="$bin_dir/ghostwriter"
config_path="${GHOSTWRITER_CONFIG:-$HOME/.ghostwriterconf}"

keep_config=0
assume_yes=0
for arg in "$@"; do
	case "$arg" in
	-y | --yes) assume_yes=1 ;;
	--keep-config) keep_config=1 ;;
	-h | --help)
		printf 'usage: uninstall.sh [--keep-config] [-y]\n'
		exit 0
		;;
	*)
		printf 'uninstall.sh: unknown argument %s\n' "$arg" >&2
		exit 2
		;;
	esac
done

if [ -f "$target" ]; then
	rm -f "$target"
	printf 'removed %s\n' "$target"
else
	printf 'nothing to remove at %s\n' "$target"
fi

remove_config=0
if [ "$keep_config" -eq 0 ] && [ -f "$config_path" ]; then
	if [ "$assume_yes" -eq 1 ]; then
		remove_config=1
	elif [ -t 0 ]; then
		printf 'remove %s as well? It contains your API key and spend caps. [y/N] ' "$config_path"
		read -r answer
		case "$answer" in
		y | Y | yes | YES) remove_config=1 ;;
		esac
	else
		printf 'keeping %s (no terminal to confirm; use -y to remove it)\n' "$config_path"
	fi
fi

if [ "$remove_config" -eq 1 ]; then
	rm -f "$config_path"
	printf 'removed %s\n' "$config_path"
elif [ -f "$config_path" ]; then
	printf 'kept %s\n' "$config_path"
fi

printf '\nsong directories were not touched; delete them yourself when you are done.\n'
