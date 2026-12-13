#!/bin/sh
# Installs the versionlock CLI from a GitHub release, checked against the
# release's checksums.txt.
#
#   VERSION   1.0.0, or latest (the default)
#   DEST      the folder to put it in (default $HOME/.local/bin)
#   BASE_URL  where releases are (default the repository's GitHub releases)
set -eu

VERSION="${VERSION:-latest}"
DEST="${DEST:-$HOME/.local/bin}"
BASE_URL="${BASE_URL:-https://github.com/VersionLock/versionlock/releases}"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  FreeBSD) os=freebsd ;;
  MINGW* | MSYS* | CYGWIN*) os=windows ;;
  *) echo "versionlock: no build for $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "versionlock: no build for $(uname -m)" >&2; exit 1 ;;
esac
if { [ "$os" = windows ] || [ "$os" = freebsd ]; } && [ "$arch" != amd64 ]; then
  echo "versionlock: no build for $os/$arch" >&2; exit 1
fi

case "$VERSION" in
  latest) url="$BASE_URL/latest/download" ;;
  v*) url="$BASE_URL/download/$VERSION" ;;
  *) url="$BASE_URL/download/v$VERSION" ;;
esac
name="versionlock_${os}_${arch}.tar.gz"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$2" "$1"
  else
    wget -q -O "$2" "$1"
  fi
}
fetch "$url/$name" "$tmp/$name"
fetch "$url/checksums.txt" "$tmp/checksums.txt"

want="$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1 }' "$tmp/checksums.txt")"
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$tmp/$name" | awk '{ print $1 }')"
elif command -v sha256 >/dev/null 2>&1; then
  got="$(sha256 -q "$tmp/$name")" # FreeBSD
else
  got="$(shasum -a 256 "$tmp/$name" | awk '{ print $1 }')"
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "versionlock: $name does not match checksums.txt; not installed" >&2
  exit 1
fi

mkdir -p "$DEST"
tar -xzf "$tmp/$name" -C "$DEST"
exe="$DEST/versionlock"
[ "$os" = windows ] && exe="$DEST/versionlock.exe"
chmod +x "$exe"
"$exe" version
