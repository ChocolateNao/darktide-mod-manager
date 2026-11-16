#!/usr/bin/env bash
# Generate a Keep-a-Changelog file from Conventional Commit subjects.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_URL="https://github.com/ChocolateNao/darktide-mod-manager"

tag=""
out=""
write_full=""
for arg in "$@"; do
	case "$arg" in
	--full) write_full=1 ;;
	*) if [ -z "$tag" ]; then tag="$arg"; else out="$arg"; fi ;;
	esac
done
out="${out:-$ROOT/dist/CHANGELOG.md}"
[ -n "$tag" ] || { echo "usage: changelog.sh <tag> [output] [--full]" >&2; exit 1; }

cd "$ROOT"

# Previous release tag. When the tag is not a real ref (local dry run) fall back
# to the last reachable tag, then to the whole history.
prev=""
if git rev-parse -q --verify "refs/tags/$tag" >/dev/null 2>&1; then
	prev=$(git describe --tags --abbrev=0 --match 'v*' "$tag^" 2>/dev/null || true)
else
	prev=$(git describe --tags --abbrev=0 --match 'v*' HEAD 2>/dev/null || true)
fi

if [ -n "$prev" ]; then
	range="$prev..HEAD"
else
	range="HEAD"
fi

commits=$(git log --pretty=format:'%s' "$range")
date=$(git log -1 --format=%cs HEAD)

section=$(mktemp)
trap 'rm -f "$section"' EXIT

printf '## [%s] - %s\n' "$tag" "$date" > "$section"
if [ -n "$prev" ]; then
	printf '\n**Full diff:** [%s...%s](%s/compare/%s...%s)\n' \
		"$prev" "$tag" "$REPO_URL" "$prev" "$tag" >> "$section"
fi

collect() {
	printf '%s\n' "$commits" | grep -E "$1" |
		sed -E 's/^[a-zA-Z]+(\([^)]*\))?!?:[[:space:]]*//; s/^/* /' || true
}

collect_other() {
	printf '%s\n' "$commits" |
		grep -Ev '^(feat|fix|refactor|perf|docs|chore|build|ci|test|style)(\([^)]*\))?!?: ' |
		grep -v '^$' |
		sed 's/^/* /' || true
}

add_section() {
	local title="$1" body="$2"
	if [ -n "$body" ]; then
		printf '\n### %s\n\n%s\n' "$title" "$body" >> "$section"
	fi
}

add_section "Added" "$(collect '^feat(\([^)]*\))?!?: ')"
add_section "Fixed" "$(collect '^fix(\([^)]*\))?!?: ')"
add_section "Changed" "$(collect '^(refactor|perf|docs)(\([^)]*\))?!?: ')"
add_section "Maintenance" "$(collect '^(chore|build|ci|test|style)(\([^)]*\))?!?: ')"
add_section "Other" "$(collect_other)"

if ! grep -q '^### ' "$section"; then
	printf '\nNo noteworthy changes.\n' >> "$section"
fi

mkdir -p "$(dirname "$out")"
cp "$section" "$out"
echo "changelog: $out (release notes, $tag)" >&2

[ -n "$write_full" ] || exit 0

# The repo changelog holds every release, newest first. Re-running a tag
# replaces its section, and older entries drop their own preamble.
full="$ROOT/CHANGELOG.md"
{
	printf '# Changelog\n\nAll notable changes to this project are documented in this file.\n'
	printf 'Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); '
	printf 'versions follow [SemVer](https://semver.org/spec/v2.0.0.html).\n\n'
	cat "$section"
	printf '\n'
	if [ -f "$full" ]; then
		awk -v hdr="## [$tag]" '
			/^## \[/ { skip = index($0, hdr) == 1; seen = 1 }
			seen && !skip { print }
		' "$full"
	fi
} > "$full.tmp"
printf '%s\n' "$(cat "$full.tmp")" > "$full"
rm -f "$full.tmp"

echo "changelog: $full (all releases)" >&2
