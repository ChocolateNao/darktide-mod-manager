#!/usr/bin/env bash
# Release artifact builder; each CI step calls one subcommand via the justfile.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="$ROOT/dist"
VERSION_SYMBOL="github.com/ChocolateNao/darktide-mod-manager/pkg/api.Version"

info() { echo "==> $*" >&2; }
die() { echo "error: $*" >&2; exit 1; }

usage() {
	cat >&2 <<'EOF'
release artifact builder
  release.sh cli-all <tag>          every CLI binary + changelog + checksums
  release.sh cli <tag> <os> <arch>  one cross-compiled CLI binary
  release.sh dmg <tag>              macOS universal app packed into a DMG and updater zip
  release.sh windows <tag>          Windows GUI exe + NSIS installer
  release.sh checksums              SHA256SUMS for dist/
EOF
}

# The CLI and the GUI read the same variable; an unstamped build reports "dev".
ldflags() { echo "-s -w -X $VERSION_SYMBOL=${1:-dev}"; }

require_tag() { [ -n "${1:-}" ] || die "tag required (for example v1.2.3)"; }

build_cli() {
	local tag="$1" os="$2" arch="$3" ext=""
	[ "$os" = windows ] && ext=".exe"
	info "cli $os/$arch"
	GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 \
		go build -trimpath -ldflags "$(ldflags "$tag")" \
		-o "$DIST/dmm-cli-$os-$arch$ext" ./cmd/cli
}

build_dmg() {
	local tag="$1" app="$ROOT/bin/darktide-mod-manager.app"
	info "macOS universal app"
	(cd "$ROOT" && wails3 task darwin:package:universal VERSION="$tag" APP_VERSION="${tag#v}")
	[ -d "$app" ] || die "wails3 did not produce $app"
	info "dmg darktide-mod-manager-$tag-macos-universal.dmg"
	hdiutil create -volname "Darktide Mod Manager" -srcfolder "$app" \
		-ov -format UDZO "$DIST/darktide-mod-manager-$tag-macos-universal.dmg"
	info "zip darktide-mod-manager-$tag-darwin-universal.zip"
	(cd "$ROOT/bin" && zip -qry "$DIST/darktide-mod-manager-$tag-darwin-universal.zip" "darktide-mod-manager.app")
}

build_windows() {
	local tag="$1" exe="$ROOT/bin/darktide-mod-manager.exe" installer="$ROOT/bin/darktide-mod-manager-amd64-installer.exe"
	info "Windows GUI + NSIS installer"
	(cd "$ROOT" && wails3 task windows:package VERSION="$tag" APP_VERSION="${tag#v}" ARCH=amd64)
	[ -f "$exe" ] || die "wails3 did not produce $exe"
	cp "$exe" "$DIST/darktide-mod-manager-$tag-windows-amd64.exe"

	[ -f "$installer" ] || installer=$(find "$ROOT/build" -name '*installer*.exe' -print -quit)
	[ -f "$installer" ] || die "NSIS installer missing under $ROOT/build"
	cp "$installer" "$DIST/darktide-mod-manager-$tag-windows-amd64-installer.exe"
}

write_checksums() {
	[ -d "$DIST" ] || die "$DIST does not exist"
	[ -n "$(find "$DIST" -maxdepth 1 -type f ! -name SHA256SUMS -print -quit)" ] ||
		die "no artifacts in $DIST"
	local -a sha
	if command -v sha256sum >/dev/null 2>&1; then
		sha=(sha256sum)
	else
		sha=(shasum -a 256)
	fi
	info "checksums in $DIST"
	(
		cd "$DIST"
		find . -maxdepth 1 -type f ! -name SHA256SUMS | sort |
			while read -r file; do "${sha[@]}" "$file"; done > SHA256SUMS
	)
}

build_all_cli() {
	local tag="$1" target
	info "go test"
	go test ./internal/... ./pkg/... ./cmd/...
	for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
		build_cli "$tag" "${target%/*}" "${target#*/}"
	done
	bash "$ROOT/scripts/changelog.sh" "$tag" "$DIST/CHANGELOG.md"
	write_checksums
}

mkdir -p "$DIST"

case "${1:-}" in
cli-all)
	require_tag "${2:-}"
	build_all_cli "$2"
	;;
cli)
	[ -n "${2:-}" ] && [ -n "${3:-}" ] && [ -n "${4:-}" ] ||
		die "usage: release.sh cli <tag> <os> <arch>"
	build_cli "$2" "$3" "$4"
	;;
dmg)
	require_tag "${2:-}"
	build_dmg "$2"
	;;
windows)
	require_tag "${2:-}"
	build_windows "$2"
	;;
checksums)
	write_checksums
	;;
*)
	usage
	exit 1
	;;
esac
