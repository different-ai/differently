#!/bin/sh
# Installs the Differently CLI and server from a GitHub release.
#
#   curl -fsSL https://different-ai.github.io/differently/install.sh | sh
#
# It downloads the release archive for this machine, checks it against the
# release's checksums.txt, and copies `differently` and `differently-server`
# into a directory. It never uses sudo and changes nothing else.
#
# Settings (environment variables):
#   DIFFERENTLY_VERSION       release to install, e.g. v0.1.0-rc.10
#                             (default: the newest release, pre-releases included)
#   DIFFERENTLY_INSTALL_DIR   where the two binaries go (default: ~/.local/bin)
#   DIFFERENTLY_DOWNLOAD_URL  where releases are served from, for a mirror
#                             (default: https://github.com/different-ai/differently/releases/download)
set -eu

REPO="different-ai/differently"

say() { printf '%s\n' "$*"; }
fail() {
  printf 'install: %s\n' "$*" >&2
  exit 1
}

# fetch URL writes the response body to stdout.
fetch() {
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO- "$1"
  else
    fail "curl or wget is needed to download the release"
  fi
}

# newest_of reads release tags, one per line, and prints the highest version.
# Numbers compare as numbers, so rc.10 is above rc.9, and a release is above
# its own candidates. Anything that is not vMAJOR.MINOR.PATCH is skipped.
newest_of() {
  LC_ALL=C awk '
    function key(tag,    v, pre, i, n, m, parts, ids, k) {
      v = tag
      sub(/^v/, "", v)
      sub(/\+.*$/, "", v)
      pre = ""
      i = index(v, "-")
      if (i > 0) {
        pre = substr(v, i + 1)
        v = substr(v, 1, i - 1)
      }
      n = split(v, parts, ".")
      k = ""
      for (i = 1; i <= 3; i++) k = k sprintf("%09d.", (i <= n ? parts[i] : 0) + 0)
      if (pre == "") return k "~"
      m = split(pre, ids, ".")
      k = k "-"
      for (i = 1; i <= m; i++) k = k (ids[i] ~ /^[0-9]+$/ ? sprintf("%09d", ids[i] + 0) : ids[i]) "."
      return k
    }
    /^v[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]*)?$/ {
      k = key($0)
      if (best == "" || k > bestkey) {
        best = $0
        bestkey = k
      }
    }
    END { if (best != "") print best }
  '
}

# newest_version prints the tag of the newest release. Every release so far is
# a pre-release, which GitHub's "latest" link skips, so the list is read
# instead: the API first, then the releases feed when the API does not answer
# (its unauthenticated limit is shared by everyone behind one address). The
# highest version in the list is taken, not the first one listed: GitHub
# orders releases of one day by name, which puts rc.9 before rc.10.
newest_version() {
  tag=$(fetch "https://api.github.com/repos/$REPO/releases?per_page=30" 2>/dev/null |
    tr ',' '\n' | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | newest_of) || true
  if [ -z "${tag:-}" ]; then
    tag=$(fetch "https://github.com/$REPO/releases.atom" 2>/dev/null |
      sed -n 's|.*/releases/tag/\([^"]*\)".*|\1|p' | newest_of) || true
  fi
  printf '%s' "${tag:-}"
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d ' ' -f 1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d ' ' -f 1
  else
    fail "sha256sum or shasum is needed to check the download"
  fi
}

main() {
  command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 ||
    fail "curl or wget is needed to download the release"
  command -v tar >/dev/null 2>&1 || fail "tar is needed to unpack the release"

  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "no release for $(uname -s). Releases cover Linux and macOS; on Windows use WSL, or build from source with 'make build'" ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) fail "no release for $(uname -m) processors. Build from source with 'make build'" ;;
  esac

  version="${DIFFERENTLY_VERSION:-}"
  if [ -z "$version" ]; then
    version=$(newest_version)
    [ -n "$version" ] || fail "could not find the newest release. Set DIFFERENTLY_VERSION, for example DIFFERENTLY_VERSION=v0.1.0-rc.10 (see https://github.com/$REPO/releases)"
  fi
  case "$version" in
    v*) ;;
    *) version="v$version" ;;
  esac
  case "$version" in
    v[0-9]*) ;;
    *) fail "'$version' is not a release version such as v0.1.0-rc.10" ;;
  esac
  case "$version" in
    *[!A-Za-z0-9.+-]*) fail "'$version' is not a release version such as v0.1.0-rc.10" ;;
  esac

  base="${DIFFERENTLY_DOWNLOAD_URL:-https://github.com/$REPO/releases/download}"
  name="differently_${version}_${os}_${arch}"
  dir="${DIFFERENTLY_INSTALL_DIR:-$HOME/.local/bin}"

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT INT TERM

  say "Downloading Differently $version for $os/$arch"
  fetch "$base/$version/$name.tar.gz" >"$tmp/$name.tar.gz" ||
    fail "could not download $base/$version/$name.tar.gz"
  fetch "$base/$version/checksums.txt" >"$tmp/checksums.txt" ||
    fail "could not download $base/$version/checksums.txt"

  want=$(awk -v f="$name.tar.gz" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/checksums.txt")
  [ -n "$want" ] || fail "checksums.txt does not list $name.tar.gz; nothing was installed"
  got=$(sha256_of "$tmp/$name.tar.gz")
  [ "$want" = "$got" ] || fail "checksum mismatch for $name.tar.gz (expected $want, got $got); nothing was installed"

  tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
  for bin in differently differently-server; do
    [ -f "$tmp/$name/$bin" ] || fail "the archive does not contain $bin; nothing was installed"
  done
  mkdir -p "$dir"
  for bin in differently differently-server; do
    # Write beside the target and rename, so a running copy is never half-written.
    cp "$tmp/$name/$bin" "$dir/.$bin.new"
    chmod 755 "$dir/.$bin.new"
    mv -f "$dir/.$bin.new" "$dir/$bin"
  done

  say "Installed differently and differently-server $version in $dir"
  case ":$PATH:" in
    *":$dir:"*) ;;
    *)
      say ""
      say "$dir is not on your PATH. Add it for this shell with:"
      say "  export PATH=\"$dir:\$PATH\""
      ;;
  esac
  say ""
  say "Next:"
  # Newer CLIs start a local server themselves; older ones need it started
  # by hand, and releases up to v0.1.0-alpha.5 have no "run" at all.
  if "$dir/differently" console --help 2>/dev/null | grep -q DIFFERENTLY_NO_LOCAL_SERVER; then
    say "  differently run -- echo hello    # runs echo in a new sandbox, on a local server it starts for the command"
    say "  differently console              # opens the local console and keeps a local server running while it is open"
    say "The local server runs in dev mode. Commands run on this machine as you, with no isolation."
    say ""
    say "Guide: https://different-ai.github.io/differently/docs/guides/quickstart/"
    return
  fi
  say "  differently-server --dev         # a local server; commands run on this machine with no isolation"
  if "$dir/differently" run --help >/dev/null 2>&1; then
    say "  differently run -- echo hello    # in another terminal"
  else
    say "  differently sandbox create --wait                 # in another terminal; prints the sandbox ID"
    say "  differently sandbox exec <id> -- echo hello"
  fi
  say ""
  say "Guide: https://different-ai.github.io/differently/docs/guides/quickstart/"
}

# Nothing runs until the whole script has arrived.
main "$@"
