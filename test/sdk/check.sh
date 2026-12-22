#!/bin/sh
# Proves the SDK packages the way someone who installs them meets them: what
# is in each one, then each installed into an empty project, and a sandbox
# created, used and deleted with it against a local differently-server --dev.
#
#   test/sdk/check.sh DIR    the packages scripts/sdk-packages.sh put in DIR
#
# PYTHON chooses the interpreter the Python packages are installed with,
# SERVER a differently-server to use in place of one built from the checkout.
# Needs npm and pip to reach their registries, for TypeScript and hatchling.
set -eu

[ $# -eq 1 ] || { echo "usage: test/sdk/check.sh DIR" >&2; exit 2; }
repo=$(cd "$(dirname "$0")/../.." && pwd)
dir=$(cd "$1" && pwd)
python=${PYTHON:-python3}
work=$(mktemp -d)
server=
cleanup() {
	[ -z "$server" ] || kill "$server" 2>/dev/null || true
	[ -z "$server" ] || wait "$server" 2>/dev/null || true
	rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
# The one file a pattern matches.
one() {
	[ $# -eq 1 ] && [ -f "$1" ] || fail "expected one package, found: $*"
	printf '%s\n' "$1"
}
# contents NAME LIST ALLOWED REQUIRED...: every line of the file LIST matches
# the expression ALLOWED, and each REQUIRED path is one of them.
contents() {
	name=$1 list=$2 allowed=$3
	shift 3
	stray=$(grep -vE "$allowed" "$list" || true)
	[ -z "$stray" ] || fail "$name holds files that do not belong in it:
$stray"
	for f in "$@"; do
		grep -qxF "$f" "$list" || fail "$name does not hold $f"
	done
	echo "$name: $(wc -l <"$list" | tr -d ' ') files"
}

version=$(sed -n 's/^appVersion: "\(.*\)"$/\1/p' "$repo/deploy/helm/differently/Chart.yaml")
# PyPI's form of it: 0.1.0-rc.12 is 0.1.0rc12.
pypi_version=$(printf '%s\n' "$version" | sed 's/-rc\./rc/')
tgz=$(one "$dir"/differently-sdk-*.tgz)
wheel=$(one "$dir"/differently_sdk-*.whl)
sdist=$(one "$dir"/differently_sdk-*.tar.gz)

step "the packages are $version on npm and $pypi_version on PyPI"
[ "$(basename "$tgz")" = "differently-sdk-$version.tgz" ] || fail "$tgz is not version $version"
[ "$(basename "$wheel")" = "differently_sdk-$pypi_version-py3-none-any.whl" ] || fail "$wheel is not version $pypi_version"
[ "$(basename "$sdist")" = "differently_sdk-$pypi_version.tar.gz" ] || fail "$sdist is not version $pypi_version"

step "each holds the SDK and nothing else"
tar -tzf "$tgz" >"$work/tgz"
contents "$(basename "$tgz")" "$work/tgz" \
	'^package/(package\.json|README\.md|LICENSE|NOTICE|src/[a-z]+\.ts|dist/[a-z]+\.(js|js\.map|d\.ts))$' \
	package/package.json package/README.md package/LICENSE package/NOTICE package/dist/index.js package/dist/index.d.ts
"$python" -c 'import sys, zipfile; print("\n".join(zipfile.ZipFile(sys.argv[1]).namelist()))' "$wheel" >"$work/wheel"
info=differently_sdk-$pypi_version.dist-info
contents "$(basename "$wheel")" "$work/wheel" \
	"^(differently/([a-z_]+\.py|py\.typed)|$info/(METADATA|WHEEL|RECORD|licenses/(LICENSE|NOTICE)))\$" \
	differently/__init__.py differently/py.typed "$info/METADATA" "$info/licenses/LICENSE" "$info/licenses/NOTICE"
tar -tzf "$sdist" >"$work/sdist"
root=differently_sdk-$pypi_version
contents "$(basename "$sdist")" "$work/sdist" \
	"^$root/(differently/([a-z_]+\.py|py\.typed)|tests/[a-z_]+\.py|PKG-INFO|README\.md|LICENSE|NOTICE|pyproject\.toml|\.gitignore)\$" \
	"$root/PKG-INFO" "$root/pyproject.toml" "$root/README.md" "$root/LICENSE" "$root/NOTICE" "$root/differently/py.typed"
for sdk in typescript python; do
	for f in LICENSE NOTICE; do
		cmp "$repo/$f" "$repo/sdk/$sdk/$f" || fail "sdk/$sdk/$f is not the repository's $f; copy it again"
	done
done

step "start differently-server --dev"
# Its own home folder, so the dev token the clients read is this server's.
bin=${SERVER:-$work/differently-server}
[ -n "${SERVER:-}" ] || (cd "$repo" && go build -o "$bin" ./cmd/differently-server)
port=$("$python" -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
mkdir "$work/home"
unset DIFFERENTLY_API_KEY DIFFERENTLY_PROJECT
export DIFFERENTLY_URL="http://127.0.0.1:$port"
HOME="$work/home" "$bin" --dev --listen "127.0.0.1:$port" >"$work/server.log" 2>&1 &
server=$!
tries=0
until curl -fsS "$DIFFERENTLY_URL/version" >/dev/null 2>&1; do
	tries=$((tries + 1))
	if [ "$tries" -ge 60 ] || ! kill -0 "$server" 2>/dev/null; then
		cat "$work/server.log" >&2
		fail "the dev server did not start"
	fi
	sleep 0.5
done
echo "running at $DIFFERENTLY_URL"

step "npm: install the tarball into an empty project, type-check against it, run a sandbox"
mkdir "$work/npm"
cp "$repo/test/sdk/npm-project.ts" "$work/npm/main.ts"
typescript=$(node -p 'require(process.argv[1]).packages["node_modules/typescript"].version' "$repo/sdk/typescript/package-lock.json")
(
	cd "$work/npm"
	printf '{"name":"clean-project","private":true,"type":"module"}\n' >package.json
	npm install --no-audit --no-fund "$tgz"
	[ "$(ls node_modules | grep -v '^@differently$' || true)" = "" ] || fail "the SDK brought dependencies"
	npm install --no-audit --no-fund --save-dev "typescript@$typescript"
	npx --no-install tsc --strict --module nodenext --target es2022 --lib es2022,dom --types "" main.ts
	HOME="$work/home" EXPECT_VERSION=$version node main.js
)

for package in "$wheel" "$sdist"; do
	step "pip: install $(basename "$package") into an empty environment, run a sandbox"
	rm -rf "$work/pip"
	"$python" -m venv "$work/pip"
	"$work/pip/bin/python" -m pip install --quiet --disable-pip-version-check "$package"
	(cd "$work" && HOME="$work/home" EXPECT_VERSION=$pypi_version \
		"$work/pip/bin/python" -I "$repo/test/sdk/pip_project.py")
done

printf '\nPASS: %s, %s and %s install and run a sandbox\n' "$(basename "$tgz")" "$(basename "$wheel")" "$(basename "$sdist")"
