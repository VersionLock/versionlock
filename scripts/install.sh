#!/bin/sh
# Installs the versionlock CLI from a GitHub release, checked against the
# release's checksums.txt.
#
#   VERSION       a release, such as 1.0.0; 1 or 1.2 for the newest 1.x or
#                 1.2.x; or latest (the default)
#   DEST          the folder to put it in (default $HOME/.local/bin)
#   BASE_URL      where releases are (default the repository's GitHub releases)
#   API_URL       where 1 or 1.2 is looked up (default the repository's
#                 releases in GitHub's API)
#   GITHUB_TOKEN  optional, for that lookup: sent to api.github.com only,
#                 where it lifts the limit on anonymous requests
set -eu

VERSION="${VERSION:-latest}"
DEST="${DEST:-$HOME/.local/bin}"
BASE_URL="${BASE_URL:-https://github.com/VersionLock/versionlock/releases}"
API_URL="${API_URL:-https://api.github.com/repos/VersionLock/versionlock/releases}"
GITHUB_TOKEN="${GITHUB_TOKEN:-}"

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

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$2" "$1"
  else
    wget -q -O "$2" "$1"
  fi
}

# Sets v to the newest published release of a major or minor version (1, or
# 1.2): GitHub's API lists no drafts, and prereleases are skipped. The token
# reaches GitHub's API only, through stdin, so no process list shows it.
newest() {
  case "$API_URL" in https://api.github.com/*) ;; *) GITHUB_TOKEN= ;; esac
  if [ -n "$GITHUB_TOKEN" ] && command -v curl >/dev/null 2>&1; then
    printf 'Authorization: Bearer %s\n' "$GITHUB_TOKEN" |
      curl -fsSL --retry 3 -H @- -o "$tmp/releases.json" "$API_URL?per_page=100"
  else
    fetch "$API_URL?per_page=100" "$tmp/releases.json"
  fi || {
    echo "versionlock: cannot list the releases at $API_URL; set VERSION to a release, such as 1.0.0" >&2
    exit 1
  }
  v="$(grep -oE '"(tag_name|prerelease)": *("[^"]*"|true|false)' "$tmp/releases.json" |
    awk -F'"' -v want="v$1." '
      $2 == "tag_name" { tag = $4 }
      $2 == "prerelease" {
        if ($3 ~ /false/ && index(tag, want) == 1 && tag ~ /^v[0-9]+\.[0-9]+\.[0-9]+$/) print substr(tag, 2)
        tag = ""
      }' |
    sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1)"
  if [ -z "$v" ]; then
    echo "versionlock: no $1.x release at $API_URL" >&2
    exit 1
  fi
}

v="${VERSION#v}"
case "$v" in
  latest) url="$BASE_URL/latest/download" ;;
  *.*.*) url="$BASE_URL/download/v$v" ;;
  *) newest "$v"; url="$BASE_URL/download/v$v" ;;
esac
name="versionlock_${os}_${arch}.tar.gz"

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
