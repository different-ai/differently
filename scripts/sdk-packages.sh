#!/bin/sh
# Builds the packages npm and PyPI get: the TypeScript SDK's tarball and the
# Python SDK's wheel and source distribution. It publishes nothing.
#
#   scripts/sdk-packages.sh OUT          into the folder OUT, which it empties
#                                        of earlier packages
#   VERSION=v0.1.0-rc.13 scripts/sdk-packages.sh OUT
#                                        also fail unless both SDKs name that
#                                        release (the release workflow's tag)
#
# Needs Node.js with npm, and Python 3.10 or newer with venv. PYTHON chooses
# the interpreter. test/sdk/check.sh proves what this makes.
set -eu

[ $# -eq 1 ] || { echo "usage: scripts/sdk-packages.sh OUT" >&2; exit 2; }
repo=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$1"
out=$(cd "$1" && pwd)
python=${PYTHON:-python3}

die() {
	printf 'sdk-packages: %s\n' "$*" >&2
	exit 1
}

npm_version=$(sed -n 's/^  "version": "\(.*\)",$/\1/p' "$repo/sdk/typescript/package.json")
python_version=$(sed -n 's/^RELEASE = "\(.*\)"$/\1/p' "$repo/sdk/python/differently/_version.py")
[ -n "$npm_version" ] && [ "$npm_version" = "$python_version" ] ||
	die "the SDKs name two versions: TypeScript \"$npm_version\", Python \"$python_version\""
if [ -n "${VERSION:-}" ] && [ "${VERSION#v}" != "$npm_version" ]; then
	die "the SDKs name $npm_version, not ${VERSION#v}; scripts/release-prep.sh sets their version before the tag"
fi

rm -f "$out"/differently-sdk-*.tgz "$out"/differently_sdk-*.whl "$out"/differently_sdk-*.tar.gz
tools=$(mktemp -d)
trap 'rm -rf "$tools"' EXIT

# npm pack runs the package's prepack, which builds dist from nothing.
(cd "$repo/sdk/typescript" && npm ci --no-audit --no-fund && npm pack --pack-destination "$out")

"$python" -m venv "$tools/venv"
"$tools/venv/bin/python" -m pip install --quiet --disable-pip-version-check build==1.6.1 twine==7.0.0
"$tools/venv/bin/python" -m build --outdir "$out" "$repo/sdk/python"
"$tools/venv/bin/python" -m twine check --strict "$out"/differently_sdk-*

ls -l "$out"
